import { afterEach, beforeAll, expect, jest, spyOn, test } from "bun:test";
import { turn as realTurn } from "@legion/test-fixtures/fake-clock";
import { useQuery } from "@tanstack/react-query";
import {
  act,
  // biome-ignore lint/style/noRestrictedImports: the bare pointer press below has no user-event form - `click` would also send the click this row proves the page has not had.
  fireEvent,
  renderHook,
  screen,
  waitFor,
  within,
} from "@testing-library/react";
import userEvent from "@testing-library/user-event";

import { endAsAReload, planner } from "./__tests__/draft-matrix-fixture";
import { onRealTurns, realClock, tick } from "./__tests__/fake-clock";
import { afterFrameAndTasks } from "./__tests__/frames";
import { pressHeld } from "./__tests__/held-press";
import { keptWrites } from "./__tests__/kept-sends-harness";
import { answerAgentStates } from "./__tests__/send-answers";
import { userOnFakeClock } from "./__tests__/user";
import { wholeText } from "./__tests__/whole-text";
import { ApiError, api, NetworkError } from "./api/client";
import { whoAmIQuery } from "./api/queries";
import {
  aliceWrite,
  assertDeleteWire,
  assertSingleDelete,
  confirmDelete,
  deleteBytes,
  deleteMode,
  deletePath,
  deleteSlot,
  earlierDeleteUncertain,
  expectBobOnFreshLoad,
  expectSavedDeleteVisible,
  identityAnswer,
  type OtherTab,
  observeDeleteFetch,
  otherTab,
  pendingDeleteRow,
  renderApp,
  seedRefusedDelete,
} from "./app-sign-out-fixture";
import { type LiveViews, liveViewsOf } from "./features/agent-view/live-views";
import { unsentDraftsOf } from "./features/conversation/unsent-drafts";
import { answerDraft, setAnswerDraft } from "./features/inbox/answer-drafts";
import { setReplyDraft, useReplyDraft } from "./features/inbox/reply-drafts";
import { emulateChromiumFocusFixup } from "./features/issue-page/chromium-focus-fixup";
import { OTHER_TABS_ANSWER_MS, type UnsentChange } from "./features/shell/sign-in-channel";
import { SEND_DEADLINE_MS } from "./features/writes/keyed-write";
import { entryNames, readEntry } from "./features/writes/tab-storage";
import { writesOf } from "./features/writes/write-store";
import "./features/agent-view/AgentConversationPage";
import "./features/margin/Margin";
import { warmMarkdownRenderer } from "./features/refs/markdown-engine";

beforeAll(async () => {
  await warmMarkdownRenderer();
});

afterEach(() => {
  window.sessionStorage.removeItem("dispatch.agents.open:alice");
});

const about = (field: string, login: string) => expect.objectContaining({ [field]: login });

const change = (label: string, key = `key of ${label}`): UnsentChange => ({ key, label });

test.each(["unknown then same", "signed out", "different login"] as const)(
  "a local sign-out with %s identity only lets a verified Alice Delete send",
  async (result) => {
    const user = userEvent.setup();
    const alice = seedRefusedDelete("alice");
    const bob = seedRefusedDelete("bob");
    const id = "local-notes";
    const lateText = `${deletePath("already-checking-notes")}/text`;
    const late = Promise.withResolvers<Response>();
    const logout = Promise.withResolvers<Response>();
    const check = Promise.withResolvers<Response>();
    let who: () => Response | Promise<Response> = () => identityAnswer("alice");
    const http = observeDeleteFetch(({ method, path }) => {
      if (path === "/auth/whoami") return who();
      if (method === "POST" && path === "/auth/logout") return logout.promise;
      if (method === "GET" && path === lateText) return late.promise;
      if (path === `${deletePath(id)}/text`) return deleteMode();
      if (method === "DELETE") return new Response(null, { status: 204 });
    });
    const app = renderApp();
    try {
      try {
        await screen.findByRole("link", { name: /^alice$/u });
        await expectSavedDeleteVisible(app.queryClient, alice);
        expect(screen.queryByText(new RegExp(bob.label))).not.toBeInTheDocument();
        expect(deleteBytes(bob.key)).toBe(bob.raw);
        const checking =
          result === "signed out"
            ? confirmDelete(
                app.queryClient,
                "already-checking-notes",
                "Delete notes already checking"
              )
            : undefined;
        const priorTraffic = checking === undefined ? [] : [`GET ${lateText}`];
        await waitFor(() =>
          expect(http.documentTraffic().map(({ method, path }) => `${method} ${path}`)).toEqual(
            priorTraffic
          )
        );

        await user.click(screen.getByRole("button", { name: "Sign out" }));
        await waitFor(() =>
          expect(http.requests.filter(({ path }) => path === "/auth/logout")).toHaveLength(1)
        );
        const queued = confirmDelete(app.queryClient, id, "Delete local notes");
        const initial = queued.raw();
        expect(JSON.parse(initial ?? "null")).toMatchObject({ phase: "N", turn: 1 });
        expect(pendingDeleteRow(queued.id)).toHaveTextContent(/waiting.*sign-in verification/i);
        const beforeHold = http.documentTraffic();
        expect(beforeHold.map(({ method, path }) => `${method} ${path}`)).toEqual(priorTraffic);

        who = () => check.promise.then((answer) => answer.clone());
        const checks = http.requests.filter(({ path }) => path === "/auth/whoami").length;
        await act(async () => {
          logout.resolve(
            result === "signed out"
              ? Response.json({ ok: true })
              : Response.json({ error: "Sign-out refused." }, { status: 403 })
          );
        });
        await waitFor(() =>
          expect(
            http.requests.filter(({ path }) => path === "/auth/whoami").length
          ).toBeGreaterThan(checks)
        );
        await act(async () => {
          check.resolve(
            identityAnswer(
              result === "signed out" ? null : result === "different login" ? "bob" : undefined
            )
          );
        });
        await afterFrameAndTasks();

        if (result === "unknown then same") {
          expect(queued.raw()).toBe(initial);
          expect(pendingDeleteRow(queued.id)).toHaveTextContent(/waiting.*sign-in verification/i);
          expect(http.documentTraffic()).toEqual([]);
          who = () => identityAnswer("alice");
          await act(() => app.queryClient.invalidateQueries({ queryKey: ["whoami"] }));
          await onRealTurns(() => http.deletes().length > 0, "a verified local Delete at fetch");
          await act(async () => queued.settled);
          assertSingleDelete(http.documentTraffic(), queued.key, id);
          expect(queued.raw()).toBeNull();
          expect(deleteBytes(alice.key)).toBe(alice.raw);
        } else {
          if (result === "signed out") {
            await screen.findByRole("link", { name: "Sign in with Google" });
            if (checking === undefined) throw new Error("No older comparison to answer late.");
            expect(checking.raw()).toBeNull();
            await act(async () => {
              late.resolve(deleteMode());
            });
            await afterFrameAndTasks();
            expect(checking.raw()).toBeNull();
            expect(pendingDeleteRow(checking.id)).not.toBeInTheDocument();
          }
          await waitFor(() => expect(queued.raw()).toBeNull());
          expect(deleteBytes(alice.key)).toBeNull();
          expect(pendingDeleteRow(queued.id)).not.toBeInTheDocument();
          expect(http.documentTraffic()).toEqual(beforeHold);
        }
        expect(deleteBytes(bob.key)).toBe(bob.raw);
      } finally {
        app.teardown();
      }
      const beforeBob = http.documentTraffic();
      who = () => identityAnswer("bob");
      await expectBobOnFreshLoad(bob);
      expect(http.documentTraffic()).toEqual(beforeBob);
    } finally {
      logout.resolve(Response.json({ ok: true }));
      check.resolve(identityAnswer("alice"));
      late.resolve(deleteMode());
      http.restore();
    }
  }
);

test("a second whoami observer cannot leave the former login's Delete saved", async () => {
  const alice = seedRefusedDelete("alice");
  const bob = seedRefusedDelete("bob");
  let login: "alice" | "bob" = "alice";
  const http = observeDeleteFetch(({ path, method }) => {
    if (path === "/auth/whoami") return identityAnswer(login);
    if (method === "DELETE") return new Response(null, { status: 204 });
  });
  const app = renderApp();
  try {
    await screen.findByRole("link", { name: /^alice$/u });
    await expectSavedDeleteVisible(app.queryClient, alice);
    const other = renderHook(() =>
      useQuery({ ...whoAmIQuery(), staleTime: Infinity }, app.queryClient)
    );
    try {
      expect(other.result.current.data?.login).toBe("alice");
      login = "bob";
      await act(() => app.queryClient.invalidateQueries({ queryKey: ["whoami"] }));
      await screen.findByRole("link", { name: /^bob$/u });
      expect(other.result.current.data?.login).toBe("bob");
      await expectSavedDeleteVisible(app.queryClient, bob);
      expect(screen.queryByText(new RegExp(alice.label))).not.toBeInTheDocument();
      expect(http.documentTraffic()).toEqual([]);
      expect(deleteBytes(alice.key)).toBeNull();
    } finally {
      other.unmount();
    }
  } finally {
    app.teardown();
    http.restore();
  }
});

test.each([
  ["GET", false, "R", 0],
  ["GET", true, "U", 1],
  ["DELETE", false, "R", 1],
  ["DELETE", true, "U", 2],
] as const)(
  "a %s 401 (earlier possible send: %s) saves %s before refresh and does not restart after sign-in",
  async (failedMethod, earlier, phase, deleteCount) => {
    const id = "expired-session-notes";
    const text = `${deletePath(id)}/text`;
    const refresh = Promise.withResolvers<Response>();
    const unauthorized = Promise.withResolvers<Response>();
    const unauthorizedStarted = Promise.withResolvers<void>();
    const refuse = () => {
      unauthorizedStarted.resolve();
      return unauthorized.promise;
    };
    let who: () => Response | Promise<Response> = () => identityAnswer("alice");
    let seedEarlier = earlier;
    const http = observeDeleteFetch(({ method, path }) => {
      if (path === "/auth/whoami") return who();
      if (method === "GET" && path === text) {
        return !seedEarlier && failedMethod === "GET" ? refuse() : deleteMode();
      }
      if (method === "DELETE") {
        return seedEarlier ? earlierDeleteUncertain() : refuse();
      }
    });
    const app = renderApp();
    try {
      await screen.findByRole("link", { name: /^alice$/u });
      const pressed = confirmDelete(app.queryClient, id, "Delete expired-session notes");
      const writes = writesOf(app.queryClient);
      if (earlier) {
        await act(async () => {
          await pressed.settled.catch(() => {});
        });
        expect(JSON.parse(pressed.raw() ?? "null")).toMatchObject({
          phase: "U",
          turn: 1,
          priorPossible: true,
          outcome: { kind: "unknown" },
        });
        assertSingleDelete(http.documentTraffic(), pressed.key, id);
        act(() => writes.unclaim(pressed.id));
        seedEarlier = false;
        const row = pendingDeleteRow(pressed.id);
        if (row === null) throw new Error("No earlier Delete notice to Retry.");
        await userEvent.setup().click(within(row).getByRole("button", { name: "Retry" }));
      }
      await act(async () => {
        await unauthorizedStarted.promise;
      });
      if (earlier && failedMethod === "GET") {
        // An independent identity read may run while the comparison is still in flight.
        const before = http.requests.length;
        await act(() => app.queryClient.invalidateQueries({ queryKey: ["whoami"] }));
        expect(http.requests.slice(before).map(({ path }) => path)).toContain("/auth/whoami");
      }
      const first = http.requests.length;
      who = () => refresh.promise.then((answer) => answer.clone());
      await act(async () => {
        unauthorized.resolve(identityAnswer(null));
      });
      const checks = () => http.requests.slice(first).filter(({ path }) => path === "/auth/whoami");
      await waitFor(() => expect(checks().length).toBeGreaterThan(0));
      const check = checks()[0];
      const ended = check?.saved.get(deleteSlot(pressed.key));
      if (typeof ended !== "string") throw new Error("The 401 ended without a saved Delete.");
      expect(checks().map(({ saved }) => saved.get(deleteSlot(pressed.key)))).toEqual(
        checks().map(() => ended)
      );
      const turn = earlier ? 2 : 1;
      expect(JSON.parse(ended)).toMatchObject({
        phase,
        login: "alice",
        id,
        turn,
        wireRevision: deleteCount,
        attempts: failedMethod === "DELETE" ? 1 : 0,
        priorPossible: earlier,
        outcome: { kind: "api", status: 401, code: "NO_IDENTITY" },
      });
      expect(pressed.raw()).toBe(ended);
      const traffic = http.documentTraffic();
      const expected = [`GET ${text}`];
      if (earlier) expected.push(`DELETE ${deletePath(id)}`, `GET ${text}`);
      if (failedMethod === "DELETE") expected.push(`DELETE ${deletePath(id)}`);
      expect(traffic.map(({ method, path }) => `${method} ${path}`)).toEqual(expected);
      for (const request of traffic) {
        if (request.method === "GET") expect(request.cache).toBe("no-store");
      }
      expect(http.deletes()).toHaveLength(deleteCount);
      for (const [index, attempt] of http.deletes().entries()) {
        assertDeleteWire(attempt, pressed.key, id, index === 0 ? 1 : 2);
      }

      act(() => writes.unclaim(pressed.id));
      await act(async () => {
        refresh.resolve(identityAnswer(null));
      });
      await screen.findByRole("link", { name: "Sign in with Google" });
      expect(pressed.raw()).toBe(ended);
      who = () => identityAnswer("alice");
      await act(() => app.queryClient.invalidateQueries({ queryKey: ["whoami"] }));
      await screen.findByRole("link", { name: /^alice$/u });
      await waitFor(() => expect(pendingDeleteRow(pressed.id)).toHaveTextContent("Sign in again."));
      await afterFrameAndTasks();
      expect(pressed.raw()).toBe(ended);
      expect(http.documentTraffic()).toEqual(traffic);
    } finally {
      app.teardown();
      unauthorized.resolve(identityAnswer(null));
      refresh.resolve(identityAnswer("alice"));
      http.restore();
    }
  }
);

test("Sign out keeps the focus while the sign-out runs", async () => {
  const user = userEvent.setup();
  const answer = Promise.withResolvers<{ ok: true }>();
  const app = renderApp({
    logout: () => answer.promise,
    whoAmI: async () => ({ event_head: "0", kind: "user", login: "alice" }),
  });
  try {
    await screen.findByText(wholeText("Signed in as alice"));
    const button = screen.getByRole("button", { name: "Sign out" });
    await pressHeld(user, button, { name: "Sign out", sent: () => app.logout.mock.calls.length });
    expect(button).toHaveTextContent("Signing out…");
  } finally {
    await act(async () => answer.resolve({ ok: true }));
    app.teardown();
  }
});

test("Retry hands the focus on at its press", async () => {
  const user = userEvent.setup();
  const answer = Promise.withResolvers<{ ok: true }>();
  const app = renderApp({
    logout: () => answer.promise,
    whoAmI: async () => ({ event_head: "0", kind: "user", login: "alice" }),
  });
  app.logout.mockRejectedValueOnce(new ApiError(403, { error: "Not now." }));
  const stopFixup = emulateChromiumFocusFixup();
  try {
    await screen.findByText(wholeText("Signed in as alice"));
    const signOut = screen.getByRole("button", { name: "Sign out" });
    await user.click(signOut);
    const retry = within(await screen.findByRole("alert")).getByRole("button", { name: "Retry" });
    act(() => retry.focus());
    await user.keyboard("{Enter}");
    await waitFor(() => expect(app.logout).toHaveBeenCalledTimes(2));
    await afterFrameAndTasks();
    expect(retry).not.toBeInTheDocument();
    expect(document.activeElement).toBe(signOut);
  } finally {
    await act(async () => answer.resolve({ ok: true }));
    stopFixup();
    app.teardown();
  }
});

const LIVE_SESSION = planner.session_id;
const LIVE_DRAFT_PREFIX = "dispatch.draft:live:";
const LIVE_DRAFT_KEY = `${LIVE_DRAFT_PREFIX}${LIVE_SESSION}`;
const ALICE_LIVE_DRAFT = "Alice's unsent live message";

function expectNoLiveDraft(views: LiveViews): void {
  expect(views.draft(LIVE_SESSION)).toBe("");
  expect(views.pendingAttachments(LIVE_SESSION)).toBe(0);
  expect(views.hasInterruptedAttachment(LIVE_SESSION)).toBe(false);
}

function answersHeardBy(listener: OtherTab | undefined): number {
  return (listener?.told ?? []).filter(
    (message) => typeof message === "object" && message !== null && "answer" in message
  ).length;
}

async function answersIn(listener: OtherTab | undefined, count: number): Promise<void> {
  await onRealTurns(
    () => answersHeardBy(listener) >= count,
    `the silent tab to have heard ${count} answers to the sign-out question`
  );
  await act(realTurn);
}

test("a sign-out discards only once Dispatch answers it, and one that fails keeps every write", async () => {
  jest.useFakeTimers();
  const user = userOnFakeClock();
  const first = Promise.withResolvers<{ ok: true }>();
  let signedIn = true;
  let logouts = 0;
  const app = renderApp({
    logout: () => {
      logouts += 1;
      if (logouts === 1) return first.promise;
      signedIn = false;
      return Promise.resolve({ ok: true });
    },
    whoAmI: async () => {
      if (!signedIn) throw new ApiError(401, { error: "unauthorized" });
      return { event_head: "0", kind: "user", login: "alice" };
    },
  });
  const tab = otherTab("tab-2");
  try {
    await screen.findByText(wholeText("Signed in as alice"));
    await waitFor(() => expect(tab.told).toContainEqual(expect.objectContaining({ here: true })));
    const live = liveViewsOf(app.queryClient);
    act(() => {
      live.keepOpen(LIVE_SESSION);
      live.setDraft(LIVE_SESSION, ALICE_LIVE_DRAFT);
      live.startAttachments(LIVE_SESSION, 1);
    });
    const attempts: string[] = [];
    void aliceWrite(app.queryClient, attempts, "CORE-1 set to done");
    void aliceWrite(app.queryClient, attempts, "CORE-2 set to done", true);
    await waitFor(() => expect(writesOf(app.queryClient).rows()).toHaveLength(2));

    await user.click(screen.getByRole("button", { name: "Sign out" }));
    await waitFor(() => expect(app.logout).toHaveBeenCalledTimes(1));
    expect(app.asked).toHaveLength(1);
    await waitFor(() => expect(tab.told).toContainEqual(about("signingOut", "alice")));
    const made = attempts.length;
    await tick(2_500);
    expect(attempts).toHaveLength(made);
    expect(writesOf(app.queryClient).rows()).toHaveLength(3);
    expect(keptWrites()).toHaveLength(3);
    expect(live.draft(LIVE_SESSION)).toBe(ALICE_LIVE_DRAFT);
    expect(live.pendingAttachments(LIVE_SESSION)).toBe(1);

    act(() => first.reject(new ApiError(403, { code: "FORBIDDEN", error: "not now" })));
    const alert = await screen.findByText(/^The sign-out did not go through\./);
    expect(alert).toHaveAttribute("role", "alert");
    expect(screen.getByText(wholeText("Signed in as alice"))).toBeTruthy();
    expect(
      writesOf(app.queryClient)
        .rows()
        .map((row) => row.label)
    ).toEqual(["CORE-1 set to done", "CORE-2 set to done"]);
    expect(keptWrites()).toHaveLength(2);
    expect(live.draft(LIVE_SESSION)).toBe(ALICE_LIVE_DRAFT);
    expect(live.pendingAttachments(LIVE_SESSION)).toBe(1);
    expect(readEntry(window.sessionStorage, LIVE_DRAFT_KEY)).toMatchObject({
      login: "alice",
      text: ALICE_LIVE_DRAFT,
      unfinishedAttachment: true,
    });
    await waitFor(() => expect(tab.told).toContainEqual(about("stillSignedIn", "alice")));
    expect(tab.told).not.toContainEqual(about("signedOut", "alice"));
    await waitFor(() => expect(attempts.length).toBeGreaterThan(made));

    await user.click(within(alert).getByRole("button", { name: "Retry" }));
    await screen.findByRole("link", { name: "Sign in with Google" });
    expect(writesOf(app.queryClient).rows()).toEqual([]);
    expect(keptWrites()).toEqual([]);
    expectNoLiveDraft(live);
    expect(entryNames(window.sessionStorage, LIVE_DRAFT_PREFIX)).toEqual([]);
    await waitFor(() => expect(tab.told).toContainEqual(about("signedOut", "alice")));
  } finally {
    realClock();
    tab.close();
    app.teardown();
  }
});

// If this test fails because it is brittle, delete it.
test("a sign-out the reader stopped does not say the person is still signed in", async () => {
  jest.useFakeTimers();
  const user = userOnFakeClock();
  const app = renderApp({
    logout: () =>
      Promise.reject(new NetworkError("/auth/logout", new TypeError("Failed to fetch"))),
    whoAmI: async () => ({ event_head: "0", kind: "user", login: "alice" }),
  });
  try {
    await screen.findByText(wholeText("Signed in as alice"));
    await user.click(screen.getByRole("button", { name: "Sign out" }));
    await waitFor(() => expect(app.logout).toHaveBeenCalledTimes(1));
    await tick(SEND_DEADLINE_MS + 1_000);
    const late = writesOf(app.queryClient)
      .rows()
      .find((row) => row.label === "Sign out");
    expect(late?.status).toBe("late");
    act(() => writesOf(app.queryClient).stop(late?.id ?? 0));
    await tick(60_000);

    const alert = await screen.findByRole("alert");
    expect(alert.textContent).toBe(
      "Dispatch has not confirmed the sign-out: it may have been made. Every change is still here. Retry ends your session, or finds it ended, and signs you out here. Retry"
    );
  } finally {
    realClock();
    app.teardown();
  }
});

test("a sign-out refused for one person is gone, its Retry with it, once another signs in from another tab", async () => {
  const user = userEvent.setup();
  let login = "alice";
  const app = renderApp({
    logout: () => Promise.reject(new ApiError(403, { code: "FORBIDDEN", error: "not now" })),
    whoAmI: async () => ({ event_head: "0", kind: "user", login }),
  });
  const tab = new BroadcastChannel("dispatch-sign-in");
  const refusal = "The sign-out did not go through. You are still signed in, with every change.";
  try {
    await screen.findByText(wholeText("Signed in as alice"));
    await user.click(screen.getByRole("button", { name: "Sign out" }));
    expect(await screen.findByText(refusal)).toBeTruthy();

    login = "bob";
    act(() => tab.postMessage("bob"));
    await screen.findByText(wholeText("Signed in as bob"));
    expect(screen.queryByText(refusal)).toBeNull();
    expect(screen.queryByRole("button", { name: "Retry" })).toBeNull();
    expect(app.logout).toHaveBeenCalledTimes(1);
  } finally {
    tab.close();
    app.teardown();
  }
});

test("another person signed in from another tab finds none of the drafts the person before kept", async () => {
  let login = "alice";
  const app = renderApp({ whoAmI: async () => ({ event_head: "0", kind: "user", login }) });
  const tab = new BroadcastChannel("dispatch-sign-in");
  const unsent = unsentDraftsOf(app.queryClient);
  const draft = { body: "Alice's unsent reply", replacement: "" };
  const reply = renderHook(() => useReplyDraft("ask-1", true));
  try {
    await screen.findByText(wholeText("Signed in as alice"));
    act(() => {
      unsent.write("composer", draft);
      unsent.keepAway("composer", {
        draft,
        owner: { issueKey: "CORE-1", kind: "issue" },
        replyTo: null,
      });
      setAnswerDraft("ask-1", "Alice's unsent answer");
      setReplyDraft("ask-1", { text: "Alice's unsent ask reply", writtenSettled: true });
    });
    expect(unsent.read("composer")).toEqual(draft);
    expect(unsent.readAway("composer", null)?.draft).toEqual(draft);
    expect(answerDraft("ask-1")).toBe("Alice's unsent answer");
    expect(reply.result.current[0].text).toBe("Alice's unsent ask reply");

    login = "bob";
    act(() => tab.postMessage("bob"));
    await screen.findByText(wholeText("Signed in as bob"));
    await waitFor(() => expect(unsent.read("composer")).toBeUndefined());
    expect(unsent.readAway("composer", null)).toBeUndefined();
    expect(answerDraft("ask-1")).toBe("");
    expect(reply.result.current[0].text).toBe("");
  } finally {
    reply.unmount();
    tab.close();
    app.teardown();
  }
});

function keptDrafts(): string[] {
  return entryNames(window.sessionStorage, "dispatch.draft:").sort();
}

test("reloading as a different reader keeps the earlier drafts private and returns them to their owner", async () => {
  let login = "alice";
  const whoAmI = async () => ({ event_head: "0", kind: "user" as const, login });
  let app = renderApp({ whoAmI });
  const tab = new BroadcastChannel("dispatch-sign-in");
  const draft = { body: "Alice's unsent reply", replacement: "" };
  const storedDrafts = () =>
    keptDrafts().map((key) => ({ key, value: window.sessionStorage.getItem(key) }));
  try {
    await screen.findByText(wholeText("Signed in as alice"));
    const unsent = unsentDraftsOf(app.queryClient);
    const live = liveViewsOf(app.queryClient);
    act(() => {
      unsent.write("composer", draft);
      unsent.keepAway("composer", {
        draft,
        owner: { issueKey: "CORE-1", kind: "issue" },
        replyTo: null,
      });
      setAnswerDraft("ask-1", "Alice's unsent answer");
      setReplyDraft("ask-1", { text: "Alice's unsent ask reply", writtenSettled: true });
      live.keepOpen(LIVE_SESSION);
      live.setDraft(LIVE_SESSION, ALICE_LIVE_DRAFT);
      live.startAttachments(LIVE_SESSION, 1);
    });
    const keptForAlice = storedDrafts();
    expect(readEntry(window.sessionStorage, LIVE_DRAFT_KEY)).toMatchObject({
      login: "alice",
      text: ALICE_LIVE_DRAFT,
      unfinishedAttachment: true,
    });

    login = "bob";
    act(() => tab.postMessage("bob"));
    await screen.findByText(wholeText("Signed in as bob"));
    await waitFor(() => expect(unsent.read("composer")).toBeUndefined());
    expectNoLiveDraft(liveViewsOf(app.queryClient));
    expect(answerDraft("ask-1")).toBe("");
    expect(unsent.readAway("composer", null)).toBeUndefined();
    expect(renderHook(() => useReplyDraft("ask-1", true)).result.current[0].text).toBe("");
    expect(storedDrafts()).toEqual(keptForAlice);

    endAsAReload(() => app.teardown());
    app = renderApp({ whoAmI });
    await screen.findByText(wholeText("Signed in as bob"));
    expectNoLiveDraft(liveViewsOf(app.queryClient));
    const reloaded = unsentDraftsOf(app.queryClient);
    expect({
      alice: keptForAlice.map(({ key }) => key),
      reloaded: {
        answer: answerDraft("ask-1"),
        away: reloaded.readAway("composer", null),
        composer: reloaded.read("composer"),
        kept: storedDrafts(),
        reply: renderHook(() => useReplyDraft("ask-1", true)).result.current[0].text,
      },
    }).toEqual({
      alice: [
        "dispatch.draft:answer:ask-1",
        "dispatch.draft:away:composer",
        LIVE_DRAFT_KEY,
        "dispatch.draft:reply:ask-1",
        "dispatch.draft:unsent:composer",
      ],
      reloaded: { answer: "", away: undefined, composer: undefined, kept: keptForAlice, reply: "" },
    });

    login = "alice";
    act(() => tab.postMessage("alice"));
    await screen.findByText(wholeText("Signed in as alice"));
    expect(reloaded.read("composer")).toEqual(draft);
    expect(reloaded.readAway("composer", null)?.draft).toEqual(draft);
    expect(answerDraft("ask-1")).toBe("Alice's unsent answer");
    expect(renderHook(() => useReplyDraft("ask-1", true)).result.current[0].text).toBe(
      "Alice's unsent ask reply"
    );
    expect(liveViewsOf(app.queryClient).draft(LIVE_SESSION)).toBe(ALICE_LIVE_DRAFT);
  } finally {
    tab.close();
    app.teardown();
  }
});

test("the same person who signs back in after sign-out can keep a new live draft", async () => {
  const user = userEvent.setup();
  let signedIn = true;
  const agentReads = [
    spyOn(api, "listAgents").mockResolvedValue([planner]),
    spyOn(api, "listAgentMessages").mockResolvedValue([]),
    spyOn(api, "getMyAgentState").mockResolvedValue({}),
  ];
  answerAgentStates().mockResolvedValue({ unread_replies: 0 });
  const app = renderApp({
    at: `/agents/${LIVE_SESSION}/live`,
    logout: async () => {
      signedIn = false;
      return { ok: true };
    },
    whoAmI: async () => {
      if (!signedIn) throw new ApiError(401, { code: "NO_IDENTITY", error: "unauthorized" });
      return { event_head: "0", kind: "user", login: "alice" };
    },
  });
  try {
    await screen.findByText(wholeText("Signed in as alice"));
    await user.click(within(await screen.findByTestId("agent-composer")).getByRole("textbox"));
    await user.paste(ALICE_LIVE_DRAFT);
    expect(readEntry(window.sessionStorage, LIVE_DRAFT_KEY)).toMatchObject({
      login: "alice",
      text: ALICE_LIVE_DRAFT,
    });

    await user.click(screen.getByRole("button", { name: "Sign out" }));
    await screen.findByRole("link", { name: "Sign in with Google" });
    expect(app.logout).toHaveBeenCalledTimes(1);

    signedIn = true;
    await act(() => app.queryClient.invalidateQueries({ queryKey: ["whoami"] }));
    await screen.findByText(wholeText("Signed in as alice"));
    const field = within(await screen.findByTestId("agent-composer")).getByRole("textbox");
    const live = liveViewsOf(app.queryClient);
    expect(field).toHaveValue("");
    expectNoLiveDraft(live);
    expect(entryNames(window.sessionStorage, LIVE_DRAFT_PREFIX)).toEqual([]);

    const newDraft = "Alice's new live message";
    await user.click(field);
    await user.paste(newDraft);
    expect(live.draft(LIVE_SESSION)).toBe(newDraft);
    expect(readEntry(window.sessionStorage, LIVE_DRAFT_KEY)).toMatchObject({
      login: "alice",
      text: newDraft,
    });
  } finally {
    app.teardown();
    for (const read of agentReads) read.mockRestore();
  }
});

test("a composer's typed text is not shown to another person signed in from another tab", async () => {
  const user = userEvent.setup();
  let login = "alice";
  const agentReads = [
    spyOn(api, "listAgents").mockResolvedValue([planner]),
    spyOn(api, "listAgentMessages").mockResolvedValue([]),
    spyOn(api, "getMyAgentState").mockResolvedValue({}),
  ];
  answerAgentStates().mockImplementation(async () => ({ unread_replies: 0 }));
  const app = renderApp({
    at: "/agents",
    whoAmI: async () => ({ event_head: "0", kind: "user", login }),
  });
  const tab = new BroadcastChannel("dispatch-sign-in");
  const typed = "Alice's words for the planner";
  try {
    await screen.findByText(wholeText("Signed in as alice"));
    const region = await screen.findByRole("region", { name: "Agents" });
    const row = (await within(region).findByRole("heading", { name: "Planner" })).closest(
      "article"
    );
    if (row === null) throw new Error("the Planner's row is missing");
    await user.click(within(row).getByRole("button", { name: "Planner" }));
    const field = await within(row).findByRole<HTMLTextAreaElement>("textbox", {
      name: "Comment",
    });
    await user.click(field);
    await user.paste(typed);
    expect(field.value).toBe(typed);

    login = "bob";
    act(() => tab.postMessage("bob"));
    await screen.findByText(wholeText("Signed in as bob"));
    await waitFor(() => expect(screen.queryAllByDisplayValue(typed).length).toBe(0));
  } finally {
    tab.close();
    app.teardown();
    for (const read of agentReads) read.mockRestore();
  }
});

test("a sign-out answered 401 discards what it said it would, and nothing goes out at the next sign-in", async () => {
  jest.useFakeTimers();
  const user = userOnFakeClock();
  let signedIn = true;
  const app = renderApp({
    logout: async () => {
      signedIn = false;
      throw new ApiError(401, { code: "NO_IDENTITY", error: "unauthorized" });
    },
    whoAmI: async () => {
      if (!signedIn) throw new ApiError(401, { code: "NO_IDENTITY", error: "unauthorized" });
      return { event_head: "0", kind: "user", login: "alice" };
    },
  });
  const tab = otherTab("tab-2");
  try {
    await screen.findByText(wholeText("Signed in as alice"));
    await waitFor(() => expect(tab.told).toContainEqual(expect.objectContaining({ here: true })));
    const attempts: string[] = [];
    void aliceWrite(app.queryClient, attempts, "CORE-1 set to done");
    await waitFor(() => expect(writesOf(app.queryClient).rows()).toHaveLength(1));

    await user.click(screen.getByRole("button", { name: "Sign out" }));
    await waitFor(() => expect(app.asked).toHaveLength(1));
    await screen.findByRole("link", { name: "Sign in with Google" });
    await waitFor(() => expect(tab.told).toContainEqual(about("signedOut", "alice")));
    expect(tab.told).not.toContainEqual(about("stillSignedIn", "alice"));
    expect(writesOf(app.queryClient).rows()).toEqual([]);
    expect(keptWrites()).toEqual([]);
    expect(screen.queryByRole("region", { name: "Kept changes" })).not.toBeInTheDocument();

    signedIn = true;
    await act(() => app.queryClient.invalidateQueries({ queryKey: ["whoami"] }));
    await screen.findByText(wholeText("Signed in as alice"));
    const made = attempts.length;
    await tick(2_500);
    expect(attempts).toHaveLength(made);
    expect(writesOf(app.queryClient).rows()).toEqual([]);
  } finally {
    realClock();
    tab.close();
    app.teardown();
  }
});

test("a session that ends under its sign-out discards, and keeps nothing for the next sign-in", async () => {
  jest.useFakeTimers();
  const user = userOnFakeClock();
  const held = Promise.withResolvers<{ ok: true }>();
  let signedIn = true;
  const app = renderApp({
    logout: () => held.promise,
    whoAmI: async () => {
      if (!signedIn) throw new ApiError(401, { error: "unauthorized" });
      return { event_head: "0", kind: "user", login: "alice" };
    },
  });
  const tab = otherTab("tab-2");
  try {
    await screen.findByText(wholeText("Signed in as alice"));
    await waitFor(() => expect(tab.told).toContainEqual(expect.objectContaining({ here: true })));
    const attempts: string[] = [];
    void aliceWrite(app.queryClient, attempts, "CORE-1 set to done");
    await waitFor(() => expect(writesOf(app.queryClient).rows()).toHaveLength(1));

    await user.click(screen.getByRole("button", { name: "Sign out" }));
    await waitFor(() => expect(app.logout).toHaveBeenCalledTimes(1));
    signedIn = false;
    await act(() => app.queryClient.invalidateQueries({ queryKey: ["whoami"] }));
    await screen.findByRole("link", { name: "Sign in with Google" });
    await waitFor(() => expect(tab.told).toContainEqual(about("signedOut", "alice")));
    expect(tab.told).not.toContainEqual(about("stillSignedIn", "alice"));
    expect(writesOf(app.queryClient).rows()).toEqual([]);
    expect(keptWrites()).toEqual([]);
    expect(screen.queryByRole("region", { name: "Kept changes" })).not.toBeInTheDocument();

    signedIn = true;
    await act(() => app.queryClient.invalidateQueries({ queryKey: ["whoami"] }));
    await screen.findByText(wholeText("Signed in as alice"));
    const made = attempts.length;
    await tick(2_500);
    expect(attempts).toHaveLength(made);
  } finally {
    realClock();
    held.resolve({ ok: true });
    tab.close();
    app.teardown();
  }
});

test("a sign-out answered 401 lands while the sign-in check cannot be read", async () => {
  const user = userEvent.setup();
  let checkable = true;
  const app = renderApp({
    logout: async () => {
      checkable = false;
      throw new ApiError(401, { code: "NO_IDENTITY", error: "unauthorized" });
    },
    whoAmI: async () => {
      if (!checkable) throw new NetworkError("/auth/whoami", new TypeError("Failed to fetch"));
      return { event_head: "0", kind: "user", login: "alice" };
    },
  });
  const tab = otherTab("tab-2");
  try {
    await screen.findByText(wholeText("Signed in as alice"));
    await waitFor(() => expect(tab.told).toContainEqual(expect.objectContaining({ here: true })));
    const attempts: string[] = [];
    void aliceWrite(app.queryClient, attempts, "CORE-1 set to done");
    await waitFor(() => expect(writesOf(app.queryClient).rows()).toHaveLength(1));

    await user.click(screen.getByRole("button", { name: "Sign out" }));
    await waitFor(() => expect(tab.told).toContainEqual(about("signedOut", "alice")));
    expect(app.logout).toHaveBeenCalledTimes(1);
    expect(writesOf(app.queryClient).rows()).toEqual([]);
    expect(keptWrites()).toEqual([]);
  } finally {
    tab.close();
    app.teardown();
  }
});

test("a 401 that is not Dispatch's own is a sign-out that did not go through", async () => {
  jest.useFakeTimers();
  const user = userOnFakeClock();
  const app = renderApp({
    logout: async () => {
      throw new ApiError(401, { error: "Unauthorized" });
    },
    whoAmI: async () => ({ event_head: "0", kind: "user", login: "alice" }),
  });
  const tab = otherTab("tab-2");
  try {
    await screen.findByText(wholeText("Signed in as alice"));
    await waitFor(() => expect(tab.told).toContainEqual(expect.objectContaining({ here: true })));
    const attempts: string[] = [];
    void aliceWrite(app.queryClient, attempts, "CORE-1 set to done");
    await waitFor(() => expect(writesOf(app.queryClient).rows()).toHaveLength(1));

    await user.click(screen.getByRole("button", { name: "Sign out" }));
    const alert = await screen.findByRole("alert");
    expect(alert).toHaveTextContent("The sign-out did not go through.");
    expect(app.logout).toHaveBeenCalledTimes(2);
    expect(screen.getByText(wholeText("Signed in as alice"))).toBeTruthy();
    expect(
      writesOf(app.queryClient)
        .rows()
        .map((row) => row.label)
    ).toEqual(["CORE-1 set to done"]);
    expect(keptWrites()).toHaveLength(1);
    await waitFor(() => expect(tab.told).toContainEqual(about("stillSignedIn", "alice")));
    expect(tab.told).not.toContainEqual(about("signedOut", "alice"));
  } finally {
    realClock();
    tab.close();
    app.teardown();
  }
});

test("the sign-out question names every tab's unsent changes, and says when a tab did not answer", async () => {
  jest.useFakeTimers();
  const user = userOnFakeClock();
  const answer = false;
  const app = renderApp({
    confirm: () => answer,
    whoAmI: async () => ({ event_head: "0", kind: "user", login: "alice" }),
  });
  const second = otherTab("tab-2", [change("CORE-4 set to backlog"), change("Labels of CORE-4")]);
  try {
    await screen.findByText(wholeText("Signed in as alice"));
    await waitFor(() =>
      expect(second.told).toContainEqual(expect.objectContaining({ here: true }))
    );
    const attempts: string[] = [];
    void aliceWrite(app.queryClient, attempts, "CORE-1 set to done");
    await waitFor(() => expect(writesOf(app.queryClient).rows()).toHaveLength(1));

    await user.click(screen.getByRole("button", { name: "Sign out" }));
    await onRealTurns(() => app.asked.length > 0, "the question, asked on the other tab's answer");
    expect(app.asked).toHaveLength(1);
    expect(app.asked[0]).toBe(
      "Sign out and discard 3 unsent changes?\n\n• CORE-1 set to done\n• CORE-4 set to backlog\n• Labels of CORE-4"
    );
    expect(second.told).toContainEqual(expect.objectContaining({ unsentOf: "alice" }));
    expect(app.logout).not.toHaveBeenCalled();

    const silent = otherTab("tab-3", "silent");
    try {
      await waitFor(() =>
        expect(silent.told).toContainEqual(expect.objectContaining({ here: true }))
      );
      await user.click(screen.getByRole("button", { name: "Sign out" }));
      await tick(OTHER_TABS_ANSWER_MS - 50);
      await onRealTurns(
        () =>
          second.told.filter((told) => Reflect.get(Object(told), "unsentOf") === "alice").length ===
          2,
        "the other tab to be asked the second question"
      );
      const beforeHello = second.told.length;
      second.say({ hello: true });
      await onRealTurns(
        () =>
          second.told.slice(beforeHello).some((told) => Reflect.get(Object(told), "here") === true),
        "this tab to answer the hello the other tab sent behind its answer"
      );
      expect(app.asked).toHaveLength(1);
      await tick(50);
      await onRealTurns(
        () => app.asked.length > 1,
        "the question, asked once the window has passed"
      );
      expect(app.asked).toHaveLength(2);
      expect(app.asked[1]).toBe(
        "Sign out and discard 3 unsent changes, and any unsent changes in your other Dispatch tabs?\n\n• CORE-1 set to done\n• CORE-4 set to backlog\n• Labels of CORE-4"
      );
    } finally {
      silent.close();
    }
    expect(app.logout).not.toHaveBeenCalled();
    expect(writesOf(app.queryClient).rows()).toHaveLength(1);
  } finally {
    realClock();
    second.close();
    app.teardown();
  }
});

test("the sign-out question names a duplicated tab's copies once, and forgets a tab that missed it", async () => {
  jest.useFakeTimers();
  const user = userOnFakeClock();
  const app = renderApp({
    confirm: () => false,
    whoAmI: async () => ({ event_head: "0", kind: "user", login: "alice" }),
  });
  const tabs: OtherTab[] = [];
  try {
    await screen.findByText(wholeText("Signed in as alice"));
    const attempts: string[] = [];
    void aliceWrite(app.queryClient, attempts, "CORE-1 set to done");
    await waitFor(() => expect(writesOf(app.queryClient).rows()).toHaveLength(1));
    const own = writesOf(app.queryClient).rows()[0]?.key ?? "";
    const copies = [change("CORE-1 set to done", own), change("CORE-4 set to backlog", "k-4")];
    tabs.push(otherTab("tab-2", copies), otherTab("tab-3", copies), otherTab("tab-4", "silent"));
    for (const other of tabs) {
      await waitFor(() =>
        expect(other.told).toContainEqual(expect.objectContaining({ here: true }))
      );
    }
    const named = "2 unsent changes";
    const listed = "\n\n• CORE-1 set to done\n• CORE-4 set to backlog";
    const elsewhere = ", and any unsent changes in your other Dispatch tabs";

    await user.click(screen.getByRole("button", { name: "Sign out" }));
    await answersIn(tabs[2], 2);
    await waitFor(() => expect(app.asked).toHaveLength(1));
    expect(app.asked[0]).toBe(`Sign out and discard ${named}${elsewhere}?${listed}`);

    await user.click(screen.getByRole("button", { name: "Sign out" }));
    await onRealTurns(
      () => app.asked.length > 1,
      "the second question, asked on the two answering tabs' answers"
    );
    expect(app.asked).toHaveLength(2);
    expect(app.asked[1]).toBe(`Sign out and discard ${named}?${listed}`);

    const beforeHello = tabs[2]?.told.length ?? 0;
    tabs[2]?.say({ hello: true });
    await waitFor(() =>
      expect(tabs[2]?.told.slice(beforeHello)).toContainEqual(
        expect.objectContaining({ here: true })
      )
    );
    const heard = answersHeardBy(tabs[2]);
    await user.click(screen.getByRole("button", { name: "Sign out" }));
    await answersIn(tabs[2], heard + 2);
    await waitFor(() => expect(app.asked).toHaveLength(3));
    expect(app.asked[2]).toBe(`Sign out and discard ${named}${elsewhere}?${listed}`);
    expect(app.logout).not.toHaveBeenCalled();
  } finally {
    realClock();
    for (const other of tabs) other.close();
    app.teardown();
  }
});

test("a lapsed tab's sign-in page lists the writes it keeps, a refused one with Discard", async () => {
  const user = userEvent.setup();
  let signedIn = true;
  const app = renderApp({
    whoAmI: async () => {
      if (!signedIn) throw new ApiError(401, { error: "unauthorized" });
      return { event_head: "0", kind: "user", login: "alice" };
    },
  });
  try {
    await screen.findByText(wholeText("Signed in as alice"));
    const attempts: string[] = [];
    void aliceWrite(app.queryClient, attempts, "CORE-7 set to todo");
    void aliceWrite(app.queryClient, attempts, "CORE-7 set to backlog", true);
    await waitFor(() => expect(writesOf(app.queryClient).rows()).toHaveLength(2));

    signedIn = false;
    await act(() => app.queryClient.invalidateQueries({ queryKey: ["whoami"] }));
    const kept = await screen.findByRole("region", { name: "Kept changes" });
    expect(kept).toHaveTextContent("Kept until you sign in again as alice:");
    expect(kept).toHaveTextContent("CORE-7 set to todo");
    expect(kept).toHaveTextContent("CORE-7 set to backlog");
    const buttons = within(kept).getAllByRole("button", { name: "Discard" });
    expect(buttons).toHaveLength(1);
    await user.click(buttons[0] as HTMLElement);
    await waitFor(() =>
      expect(
        writesOf(app.queryClient)
          .rows()
          .map((row) => row.label)
      ).toEqual(["CORE-7 set to todo"])
    );
    expect(kept.textContent).not.toContain("CORE-7 set to backlog");
    expect(keptWrites()).toHaveLength(1);
  } finally {
    app.teardown();
  }
});

test("the sign-in link of a lapsed tab raises no leave prompt", async () => {
  const user = userEvent.setup();
  let signedIn = true;
  const app = renderApp({
    whoAmI: async () => {
      if (!signedIn) throw new ApiError(401, { error: "unauthorized" });
      return { event_head: "0", kind: "user", login: "alice" };
    },
  });
  const asksBeforeLeaving = () => {
    const leaving = new Event("beforeunload", { cancelable: true });
    window.dispatchEvent(leaving);
    return leaving.defaultPrevented;
  };
  const stay = (event: Event) => event.preventDefault();
  window.addEventListener("click", stay);
  try {
    await screen.findByText(wholeText("Signed in as alice"));
    const attempts: string[] = [];
    void aliceWrite(app.queryClient, attempts, "CORE-7 set to todo");
    await waitFor(() => expect(writesOf(app.queryClient).rows()).toHaveLength(1));
    signedIn = false;
    await act(() => app.queryClient.invalidateQueries({ queryKey: ["whoami"] }));
    const link = await screen.findByRole("link", { name: "Sign in with Google" });
    expect(asksBeforeLeaving()).toBe(true);

    await user.click(link);
    expect(asksBeforeLeaving()).toBe(false);
    // has not had.
    fireEvent.pointerDown(document.body);
    expect(asksBeforeLeaving()).toBe(true);
  } finally {
    window.removeEventListener("click", stay);
    app.teardown();
  }
});
