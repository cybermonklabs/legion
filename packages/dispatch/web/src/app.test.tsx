import { beforeAll, expect, jest, type Mock, spyOn, test } from "bun:test";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { act, render, screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { MemoryRouter, type NavigateFunction, useLocation, useNavigate } from "react-router-dom";

import { realClock, tick } from "./__tests__/fake-clock";
import { nextFrame } from "./__tests__/frames";
import { graphNode } from "./__tests__/graph-fixture";
import { keptWrites, keyMinted } from "./__tests__/kept-sends-harness";
import { installFakeLiveSockets } from "./__tests__/live-socket-harness";
import { answerIssuePatches } from "./__tests__/send-answers";
import { userOnFakeClock } from "./__tests__/user";
import { wholeText } from "./__tests__/whole-text";
import { ApiError, api, NetworkError } from "./api/client";
import * as liveSocket from "./api/live-socket";
import { liveSocketFor } from "./api/live-socket";
import { myRepliesCountQuery } from "./api/queries";
import type { AuthenticatedUser, Comment, IssueDetails } from "./api/types";
import { AuthGate, unsentChanges } from "./app";
import { CREDENTIALS_PATH, INBOX_PATH } from "./app-route-paths";
// These route and shell modules load lazily in the app. The desktop shell row checks only the
// layout, so it can unmount both renders before the issue route loads. React can then report the
// completed import outside `act` in another row. Load these modules before any row mounts the app.
import "./features/document/DocumentPage";
import "./features/issue-page/IssuePage";
import "./features/issue-page/IssueOutlinePage";
import "./features/margin/Margin";
import "./features/project/ProjectPage";
import { issueDetails } from "./features/issue-page/decisions-filter/decisions-fixtures";
import { readComment } from "./features/issue-page/outline-fixtures";
import { stubReads } from "./features/issue-page/slots/stage-fixtures";
import { warmMarkdownRenderer } from "./features/refs/markdown-engine";
import { buildIssuePath } from "./features/refs/page-routes";
import { MD_VIEWPORT_QUERY } from "./features/shell/useDialog";
import { userPreferenceStorageKey } from "./features/shell/userPreference";
import { SendStoppedError } from "./features/writes/keyed-write";
import { plainWrite, writesOf } from "./features/writes/write-store";
import * as browserTimings from "./lib/browser-timings";
import * as rum from "./lib/rum";

// The rows draw through the shared renderer, whose Markdown engine loads lazily, and they run in
// random order, so the file loads the engine before its first row, whichever row that is.
beforeAll(async () => {
  await warmMarkdownRenderer();
});

// The shell draws the page inside it, so an answer that draws the shell again draws the whole page
// again, a long thread with it. The Inbox number's reads answer on every event that moves a count:
// the number they make is drawn again, and the shell is not.
test("an answer of the Inbox number's reads draws the number again and not the shell around the page", async () => {
  const whoAmI = spyOn(api, "whoAmI").mockResolvedValue({
    event_head: "0",
    kind: "user",
    login: "alice",
  });
  // The desktop shell, whose sidebar draws the Inbox number.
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
  const listIssues = spyOn(api, "listIssues").mockResolvedValue([]);
  const listProjects = spyOn(api, "listProjects").mockResolvedValue([]);
  const getMyState = spyOn(api, "getMyState").mockResolvedValue({});
  const getInbox = spyOn(api, "getInbox").mockResolvedValue([]);
  const sockets = installFakeLiveSockets();
  const shellDraws = spyOn(liveSocket, "useLiveSocketPill");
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
    await waitFor(() =>
      expect(queryClient.getQueryData(myRepliesCountQuery().queryKey)).toBeDefined()
    );
    expect(shellDraws).toHaveBeenCalled();
    const drawn = shellDraws.mock.calls.length;
    const unread = queryClient.getQueryData<number>(myRepliesCountQuery().queryKey) ?? 0;
    act(() => {
      queryClient.setQueryData(myRepliesCountQuery().queryKey, unread + 7);
    });
    expect(shellDraws).toHaveBeenCalledTimes(drawn);
  } finally {
    view.unmount();
    liveSocketFor(queryClient).close();
    sockets.restore();
    shellDraws.mockRestore();
    whoAmI.mockRestore();
    window.matchMedia = originalMatchMedia;
    listIssues.mockRestore();
    listProjects.mockRestore();
    getMyState.mockRestore();
    getInbox.mockRestore();
    queryClient.clear();
  }
});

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
    // The shell is drawn once the draft stores have loaded for its person (`shellFor` in
    // `AuthGate`), a render after the sign-in check answers, and the event feed opens its socket
    // in the shell's own effect: so the socket is waited for, not read the moment the text shows.
    const socket = await waitFor(() => sockets.latest());
    act(() => socket.open());
    const { sub } = socket.subscribed("events");
    expect(socket.closedWith).toBeUndefined();

    await user.click(screen.getByRole("button", { name: "Sign out" }));

    await waitFor(() => expect(logout).toHaveBeenCalled());
    await screen.findByRole("link", { name: "Sign in with Google" });

    // The feed left with the signed-in shell, and with it the socket's last subscription.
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

/** A write alice pressed, made under the app's own store: each attempt is recorded with the login
 *  it went under, and fails as a dropped connection does, so the store keeps trying it; one with
 *  `refuse` is refused by Dispatch instead and stays for Retry. */
function aliceWrite(
  queryClient: QueryClient,
  attempts: string[],
  refuse = false
): Promise<unknown> {
  // The press is the person's: what it starts on the page lands inside `act`, as a press does.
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

// W26. Someone else signs in from another tab of this browser: the session cookie is the browser's,
// so this tab's writes would go out as bob. The other tab tells this one (`dispatch-sign-in`), it
// reads who is signed in again, and every write alice pressed - one still being tried, one refused
// and waiting for her Retry - is dropped, in memory and in the tab's storage, its trying stopped,
// and nothing more goes out at all, as alice or as bob.
test("a sign-in from another tab drops every write of the person before, stops it and sends nothing", async () => {
  // On the fake clock from the first render: the retry's backoff below is a timer this test
  // moves the clock past, rather than one it waits out.
  jest.useFakeTimers();
  const sockets = installFakeLiveSockets();
  let login = "alice";
  const whoAmI = spyOn(api, "whoAmI").mockImplementation(async () => ({
    event_head: "0",
    kind: "user",
    login,
  }));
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
  const otherTab = new BroadcastChannel("dispatch-sign-in");
  try {
    await screen.findByText(wholeText("Signed in as alice"));
    const attempts: string[] = [];
    const out = aliceWrite(queryClient, attempts);
    const refused = aliceWrite(queryClient, attempts, true);
    await waitFor(() =>
      expect(
        writesOf(queryClient)
          .rows()
          .map((row) => row.status)
      ).toEqual(["sending", "refused"])
    );
    expect(keptWrites()).toHaveLength(2);
    expect(await refused).toBeInstanceOf(ApiError);

    login = "bob";
    act(() => otherTab.postMessage("bob"));
    await screen.findByText(wholeText("Signed in as bob"));
    await waitFor(() => expect(writesOf(queryClient).rows()).toEqual([]));
    expect(await out).toBeInstanceOf(SendStoppedError);
    expect(keptWrites()).toEqual([]);
    const made = attempts.length;
    // Past the first retry's backoff: nothing more went out, under anyone's name.
    await tick(2_500);
    expect(attempts).toHaveLength(made);
    expect(attempts.every((attempted) => attempted === "alice")).toBe(true);
    expect(whoAmI.mock.calls.length).toBeGreaterThan(1);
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

// W32. A session that lapses keeps the person's own writes: whoami answers 401 and the page shows
// the sign-in page, every write stops trying and nothing more goes out, but both writes - one out,
// one refused and holding Retry - stay, in memory and in the tab's storage. Once the same person
// signs in again, the one out goes on under its key and lands, and the refusal is still there.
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

// (b) Signing out discards the person's own writes, so it asks first while any is unsent, naming
// each: Cancel keeps them signed in with every write as it was. Confirmed, and once Dispatch has
// answered the sign-out (W48), every write - one still being tried, a refusal waiting for Retry -
// stops and goes, nothing of either is left in the tab, the page stops asking to confirm leaving,
// and every other tab of the browser is told whose writes to drop.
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

    await user.click(screen.getByRole("button", { name: "Sign out" }));
    await waitFor(() => expect(asked).toHaveLength(1));
    expect(asked).toEqual([
      "Sign out and discard 2 unsent changes?\n\n• CORE-1 set to done\n• CORE-2 set to done",
    ]);
    expect(logout).not.toHaveBeenCalled();
    expect(screen.getByText(wholeText("Signed in as alice"))).toBeTruthy();
    expect(writesOf(queryClient).rows()).toHaveLength(2);
    expect(keptWrites()).toHaveLength(2);

    answer = true;
    // The declined question leaves the sign-out's write settling, and the control disabled until
    // it has: a press lands on it once it is pressable again.
    await waitFor(() => expect(screen.getByRole("button", { name: "Sign out" })).toBeEnabled());
    await user.click(screen.getByRole("button", { name: "Sign out" }));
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

// (b) The person signed out in another tab of this browser: this tab drops every write they pressed
// - out or refused - and stops trying it, so no tab holds a write whose kept file another tab let
// go of. A session that lapses with no sign-out keeps them instead (the W32 test above).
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
  // A write this tab keeps is resumed from its stored request through `api.send`, which no spy
  // above covers: it is answered here as `aliceWrite`'s own attempts answer, failing at the
  // connection, so a resumed attempt reaches no network.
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

// INFRA-292's precondition. The event feed's first subscription resumes from the sign-in check's
// `event_head`, which is sound only while every read the page makes, and its socket, wait for that
// answer: a read made before it could miss an event committed between the read and the head, and
// the replay from the head would not bring that event back.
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
  // Every other method of the client, held unanswered: one called before whoami answers is the
  // failure under test, and the reads after it never answer, which nothing here waits on.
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
  const listProjectArtifacts = spyOn(api, "listProjectArtifacts").mockResolvedValue([]);
  // No architecture source: the bare project path opens on Issues.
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
  // The document route reads the artifact by its id, with its text, blocks, discussion and
  // graph edges: answered with the API's own empty shapes, since this row is about the routing.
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
    spyOn(api, "getArtifact").mockResolvedValue(artifact),
    spyOn(api, "getArtifactText").mockResolvedValue({
      markdown: "",
      token: "sha256:design-notes",
      version: null,
      unsettled: true,
    }),
    spyOn(api, "getArtifactBlocks").mockResolvedValue([]),
    spyOn(api, "listArtifactComments").mockResolvedValue([]),
    spyOn(api, "listArtifactAsks").mockResolvedValue([]),
    spyOn(api, "getArtifactSubscribers").mockResolvedValue([]),
    spyOn(api, "getReferences").mockResolvedValue({
      edges: [],
      node: graphNode({ id: "artifact-1", kind: "artifact" }),
    }),
  ];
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

/** The address the router holds, which a row reads to assert the path it moved to. */
const routerAddress = { pathname: "" };
function RouterAddress(): null {
  routerAddress.pathname = useLocation().pathname;
  return null;
}

test("a change between two tabs of a project keeps the project page mounted, since one entry of ROUTES draws both paths", async () => {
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
  const user = userEvent.setup();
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
  const listProjectArtifacts = spyOn(api, "listProjectArtifacts").mockResolvedValue([]);
  const listProjectArchitectureSources = spyOn(
    api,
    "listProjectArchitectureSources"
  ).mockResolvedValue([]);
  const queryClient = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  const view = render(
    <MemoryRouter initialEntries={["/projects/CORE/issues"]}>
      <QueryClientProvider client={queryClient}>
        <AuthGate />
        <RouterAddress />
      </QueryClientProvider>
    </MemoryRouter>
  );

  try {
    await screen.findByRole("heading", { name: "Core" });
    const tabs = screen.getByRole("tablist", { name: "Project" });
    expect(routerAddress.pathname).toBe("/projects/CORE/issues");

    await user.click(within(tabs).getByRole("tab", { name: "Documents" }));
    await waitFor(() => expect(routerAddress.pathname).toBe("/projects/CORE/documents"));
    expect(screen.getByRole("tab", { name: "Documents" })).toHaveAttribute("aria-selected", "true");
    // The router moved from one path of the project's entry to another, and React kept the
    // page's tree: the tab list is the very node drawn before the press, not a new page's.
    expect(screen.getByRole("tablist", { name: "Project" })).toBe(tabs);
  } finally {
    view.unmount();
    listProjectArchitectureSources.mockRestore();
    getInbox.mockRestore();
    getMyState.mockRestore();
    listIssues.mockRestore();
    listProjectArtifacts.mockRestore();
    listProjects.mockRestore();
    whoAmI.mockRestore();
    window.matchMedia = originalMatchMedia;
  }
});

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
    expect(listMyAnswers).toHaveBeenCalledWith({ limit: 50, offset: 0 });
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

// W16. A sign-in check that comes back 401 ends this page's session, so every read it holds goes,
// as a sign-out's do: the sign-in that follows answers with an `event_head` of its own, which the
// feed resumes from, and a row read before it would be older than that head with nothing to
// bring it up to date. A transient failure (above) is not that: it keeps what the page holds.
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
    // The check itself stays, so the gate keeps showing sign-in rather than reading it again.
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

// A stored choice removes the rail at the same Threads address, then a link changes the page;
// see the module doc of `components/focus-place.ts`.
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

/** The issue whose key an item's address names, and the issue that owns the item. */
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
/** A comment of the owner issue, its address under the other issue's key, which the rows load,
 *  and its address under its own issue's key, which the page goes to. */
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

/** The router's navigate, which a row calls as a followed link or the browser's Back does. */
const router: { navigate?: NavigateFunction } = {};
function RouterNavigate(): null {
  router.navigate = useNavigate();
  return null;
}

/** The owner issue's row of `OWNED_COMMENT`, or null where none is drawn. */
const OWNED_ROW = `[data-node-row][data-node-id="${OWNED_COMMENT.id}"]`;
function ownedRow(): HTMLElement | null {
  return document.querySelector<HTMLElement>(OWNED_ROW);
}

/**
 * The shell on the new issue page at a desktop width, loaded at the address of `OWNED_COMMENT`
 * under `ADDRESSED_ISSUE`'s key, with every read of both issues' pages answered but two, each held
 * until the row lets it go: the comment's own read, whose answer sends the page to the issue that
 * owns it (`useItemLanding`), and the owner issue's read.
 */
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
    spyOn(api, "getIssueSubscribers").mockResolvedValue([]),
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
    /** Answers the comment's own read, held until now. */
    answerComment: () => act(async () => comment.resolve()),
    /** Answers the owner issue's read, held until now. */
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

// The owner issue read stays out while the shell's landing is checked, then answers for the
// addressed-row check. Back, Forward and following the same address again each renew permission;
// see the module doc of `components/focus-place.ts`.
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

// Before the reader acts, the move to the owner issue lands as the address itself would: the
// shell's page change on main, then the owner issue's row of the comment.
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
  // The issue route reads the issue and its discussion. Nothing here is about the issue, and no
  // Dispatch answers them, so they are answered at the client with the failure the page has
  // always seen rather than reaching the network.
  const unread = new NetworkError("/api/v1/issues/CORE-1", new TypeError("Failed to fetch"));
  const issueReads = [
    spyOn(api, "getIssue").mockRejectedValue(unread),
    spyOn(api, "listComments").mockRejectedValue(unread),
    spyOn(api, "listIssueAsks").mockRejectedValue(unread),
  ];
  // An issue route: the shell's margin controls only exist where the route has a margin, and
  // this test is about the collapse preferences surviving a remount, not about the Inbox.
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
      // The separator resizes under a held pointer, so a click would drag it rather than reach it
      // from the keyboard, which is what this row measures.
      // The margin's code arrives after the shell's first paint (`MarginColumn.tsx`), so its
      // separator is waited for rather than read beside the navigation.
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
    // A failure under the first render must not leave these to the rows after it: a spy left in
    // place keeps the calls it recorded here, and `spyOn` on it again hands back the same mock.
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

/** The shell and sign-in page share this client as the test changes what whoami answers. */
function renderIdentity(whoAmI: () => Promise<AuthenticatedUser>) {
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
    spyOn(api, "getMyState").mockResolvedValue({}),
    spyOn(api, "getInbox").mockResolvedValue([]),
  ];
  const queryClient = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  const view = render(
    <MemoryRouter initialEntries={["/"]}>
      <QueryClientProvider client={queryClient}>
        <AuthGate />
      </QueryClientProvider>
    </MemoryRouter>
  );
  return {
    queryClient,
    teardown: () => {
      view.unmount();
      liveSocketFor(queryClient).close();
      for (const spy of spies) spy.mockRestore();
      window.matchMedia = originalMatchMedia;
    },
  };
}

async function renderSignedIn(whoAmI: () => Promise<AuthenticatedUser>) {
  const { teardown } = renderIdentity(whoAmI);
  await screen.findByText(wholeText("Signed in as alice"));
  return teardown;
}

function seedIdentityWrite(key: string, fields: Record<string, unknown>) {
  const slot = `dispatch.write:${key}`;
  const bytes = JSON.stringify({
    carried: "PATCH",
    detail: null,
    key,
    kind: "retired-kind",
    label: "Retired change",
    login: "alice",
    presentation: "indicator",
    pressedAt: Date.now(),
    request: { body: { status: "done" }, method: "PATCH", path: "/api/v1/issues/CORE-1" },
    sent: true,
    state: { status: "sending" },
    target: null,
    version: 1,
    ...fields,
  });
  sessionStorage.setItem(slot, bytes);
  return { bytes, slot };
}

test("an unreadable kept write stays shown on the sign-in page after a lapse, with Reload and Discard, and sends nothing (cannot read)", async () => {
  const user = userEvent.setup();
  const sockets = installFakeLiveSockets();
  const send = spyOn(api, "send").mockResolvedValue({} as never);
  const reload = spyOn(window.location, "reload").mockImplementation(() => undefined);
  const key = keyMinted(Date.now());
  const privateKey = keyMinted(Date.now() - 100);
  const owned = seedIdentityWrite(key, {});
  const ownerless = seedIdentityWrite(privateKey, {
    label: "private-label-7698",
    login: undefined,
  });
  let signedIn = true;
  const { queryClient, teardown } = renderIdentity(async () => {
    if (!signedIn) throw new ApiError(401, { error: "unauthorized" });
    return { event_head: "0", kind: "user", login: "alice" };
  });
  try {
    await screen.findByText("Retired change");
    expect(sessionStorage.getItem(owned.slot)).toBe(owned.bytes);
    expect(sessionStorage.getItem(ownerless.slot)).toBe(ownerless.bytes);
    expect(unsentChanges(writesOf(queryClient), "alice")).toEqual([
      { key, label: "Retired change" },
    ]);

    signedIn = false;
    await act(async () => {
      await queryClient.invalidateQueries({ queryKey: ["whoami"] });
    });
    await screen.findByRole("link", { name: "Sign in with Google" });
    const kept = screen.getByRole("region", { name: "Kept changes" });
    const ownedRow = within(kept).getByText("Retired change").closest("li");
    const ownerlessRow = within(kept)
      .getByText("A change kept by another version of Dispatch")
      .closest("li");
    if (ownedRow === null || ownerlessRow === null)
      throw new Error("The kept entries need list rows");
    expect(ownedRow.parentElement?.parentElement).toHaveTextContent("Changes for alice:");
    expect(ownerlessRow.parentElement?.parentElement).not.toHaveTextContent("alice");
    expect(kept.outerHTML).not.toContain("private-label-7698");
    expect(kept.outerHTML).not.toContain(privateKey);
    expect(kept.outerHTML).not.toContain(key);
    expect(send).not.toHaveBeenCalled();

    for (const [row, { bytes, slot }] of [
      [ownedRow, owned],
      [ownerlessRow, ownerless],
    ] as const) {
      expect(sessionStorage.getItem(slot)).toBe(bytes);
      await user.click(within(row).getByRole("button", { name: "Reload" }));
      expect(sessionStorage.getItem(slot)).toBe(bytes);
      await user.click(within(row).getByRole("button", { name: "Discard" }));
      expect(sessionStorage.getItem(slot)).toBeNull();
    }
    expect(reload).toHaveBeenCalledTimes(2);
    expect(screen.queryByRole("region", { name: "Kept changes" })).toBeNull();
    expect(send).not.toHaveBeenCalled();
  } finally {
    teardown();
    sockets.restore();
    reload.mockRestore();
    send.mockRestore();
    sessionStorage.removeItem(owned.slot);
    sessionStorage.removeItem(ownerless.slot);
  }
});

test("a page that loads signed out shows no kept write and sends none, and the entry shows once the same login signs in (cannot read)", async () => {
  const sockets = installFakeLiveSockets();
  const send = spyOn(api, "send").mockResolvedValue({} as never);
  const unreadable = seedIdentityWrite(keyMinted(Date.now()), {});
  const key = keyMinted(Date.now() - 100);
  const readable = seedIdentityWrite(key, {
    kind: plainWrite.name,
    label: "Readable change",
    state: {
      refusal: { code: null, kind: "api", message: "Not allowed", status: 422 },
      status: "refused",
    },
  });
  let signedIn = false;
  const { queryClient, teardown } = renderIdentity(async () => {
    if (!signedIn) throw new ApiError(401, { error: "unauthorized" });
    return { event_head: "0", kind: "user", login: "alice" };
  });
  const writes = writesOf(queryClient);
  const resume = spyOn(writes, "resume");
  try {
    await screen.findByRole("link", { name: "Sign in with Google" });
    expect(screen.queryByRole("region", { name: "Kept changes" })).toBeNull();
    expect(screen.queryByText(/Retired change|Readable change/)).toBeNull();
    expect(resume).not.toHaveBeenCalled();
    expect(send).not.toHaveBeenCalled();
    expect(sessionStorage.getItem(unreadable.slot)).toBe(unreadable.bytes);
    expect(sessionStorage.getItem(readable.slot)).toBe(readable.bytes);

    signedIn = true;
    await act(async () => {
      await queryClient.invalidateQueries({ queryKey: ["whoami"] });
    });
    await screen.findByText(wholeText("Signed in as alice"));
    expect(resume).toHaveBeenCalledTimes(1);
    expect(resume).toHaveBeenCalledWith("alice");
    expect(writes.rows()).toMatchObject([{ key, label: "Readable change" }]);
    expect(sessionStorage.getItem(unreadable.slot)).toBe(unreadable.bytes);
    const pending = within(screen.getByRole("region", { name: "Pending changes" }));
    expect(pending.getByText("Retired change")).toBeVisible();
    expect(pending.getByText(/Readable change/)).toBeVisible();
    expect(send).not.toHaveBeenCalled();
  } finally {
    resume.mockRestore();
    teardown();
    sockets.restore();
    send.mockRestore();
    sessionStorage.removeItem(unreadable.slot);
    sessionStorage.removeItem(readable.slot);
  }
});

test("a quiet write that storage refused is named on a lapse without promising it will survive a reload", async () => {
  const sockets = installFakeLiveSockets();
  const storage = sessionStorage;
  const setItem = storage.setItem;
  Object.defineProperty(storage, "setItem", {
    configurable: true,
    value: (key: string, value: string) => {
      if (key.startsWith("dispatch.write:")) throw new Error("Storage refused");
      setItem(key, value);
    },
    writable: true,
  });
  let signedIn = true;
  const { queryClient, teardown } = renderIdentity(async () => {
    if (!signedIn) throw new ApiError(401, { error: "unauthorized" });
    return { event_head: "0", kind: "user", login: "alice" };
  });
  const answer = Promise.withResolvers<unknown>();
  const writes = writesOf(queryClient);
  try {
    await screen.findByText(wholeText("Signed in as alice"));
    act(() => {
      void writes
        .run({
          detail: null,
          kind: plainWrite,
          label: "Read mark",
          method: "PUT",
          presentation: "quiet",
          write: () => answer.promise,
        })
        .catch(() => undefined);
    });
    const row = writes.rows().find((write) => write.label === "Read mark");
    expect(row).toMatchObject({ login: "alice", storageRefused: true });
    if (row === undefined) throw new Error("The read mark was not pressed");
    expect(storage.getItem(`dispatch.write:${row.key}`)).toBeNull();
    expect(unsentChanges(writes, "alice")).toContainEqual({ key: row.key, label: "Read mark" });
    expect(unsentChanges(writes, "bob")).toEqual([]);
    signedIn = false;
    await act(async () => {
      await queryClient.invalidateQueries({ queryKey: ["whoami"] });
    });
    await screen.findByRole("link", { name: "Sign in with Google" });
    const kept = screen.getByRole("region", { name: "Kept changes" });
    expect(kept).toHaveTextContent(
      "Read mark — This browser refused to keep this change, so a reload loses it."
    );
    expect(kept).not.toHaveTextContent("Kept until");
    expect(kept).not.toHaveTextContent("It is still being sent.");
  } finally {
    await act(async () => {
      writes.clear();
      answer.resolve({});
    });
    teardown();
    sockets.restore();
    Object.defineProperty(storage, "setItem", {
      configurable: true,
      value: setItem,
      writable: true,
    });
  }
});

test("the connection pill follows the live socket: none while it connects, Reconnecting… once lost, and a Reload once two minutes pass", async () => {
  const sockets = installFakeLiveSockets();
  const teardown = await renderSignedIn(async () => ({
    event_head: "0",
    kind: "user",
    login: "alice",
  }));
  // The shell is drawn a render after the sign-in check answers, once the draft stores have loaded
  // (`shellFor` in `AuthGate`), and its event feed opens the socket in an effect of its own.
  await waitFor(() => expect(sockets.sockets).toHaveLength(1));
  // Every timer the socket sets from here on runs on the test's clock.
  jest.useFakeTimers();
  const random = spyOn(Math, "random").mockReturnValue(0.5);
  try {
    expect(sockets.sockets).toHaveLength(1);
    expect(screen.queryByTestId("connection-pill")).not.toBeInTheDocument();
    act(() => sockets.latest().open());
    expect(screen.queryByTestId("connection-pill")).not.toBeInTheDocument();

    act(() => sockets.latest().drop(1006));
    expect(screen.getByTestId("connection-pill").textContent).toBe("Reconnecting…");

    // Every reconnect fails for two minutes: the page says so, and keeps trying underneath.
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

    // With every draw at half, the retries open at 113.5 s and 136 s (each waits 22.5 s once the
    // backoff is capped): the next attempt, at 136 s, opens, and the pill goes.
    const attempts = sockets.sockets.length;
    act(() => jest.advanceTimersByTime(16_000));
    expect(sockets.sockets).toHaveLength(attempts + 1);
    act(() => sockets.latest().open());
    expect(screen.queryByTestId("connection-pill")).not.toBeInTheDocument();

    // A rotation (4001) reopens without one.
    act(() => sockets.latest().drop(4001));
    expect(screen.queryByTestId("connection-pill")).not.toBeInTheDocument();
  } finally {
    // A zero-delay timer scheduled on Bun's fake clock (here the event feed's refresh after the
    // reopen at 121 s) stalls every later `waitFor` in the process once real timers are back,
    // even when it was cleared; `realClock` runs it before it puts the real clock back.
    realClock();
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
    // Dispatch ends the socket of a caller that no longer resolves; the next handshake is refused.
    act(() => sockets.latest().drop(1008));
    await screen.findByRole("link", { name: "Sign in with Google" });
  } finally {
    teardown();
    sockets.restore();
  }
});
