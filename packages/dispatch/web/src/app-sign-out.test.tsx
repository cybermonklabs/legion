import { afterEach, beforeAll, expect, jest, spyOn, test } from "bun:test";
import { turn as realTurn } from "@legion/test-fixtures/fake-clock";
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
import { aliceWrite, type OtherTab, otherTab, renderApp } from "./app-sign-out-fixture";
import { type LiveViews, liveViewsOf } from "./features/agent-view/live-views";
import { unsentDraftsOf } from "./features/conversation/unsent-drafts";
import { answerDraft, setAnswerDraft } from "./features/inbox/answer-drafts";
import { setReplyDraft, useReplyDraft } from "./features/inbox/reply-drafts";
import { emulateChromiumFocusFixup } from "./features/issue-page/chromium-focus-fixup";
import { OTHER_TABS_ANSWER_MS, type UnsentChange } from "./features/shell/sign-in-channel";
import { SEND_DEADLINE_MS } from "./features/writes/keyed-write";
import { entryNames, readEntry } from "./features/writes/tab-storage";
import { plainWrite, writesOf } from "./features/writes/write-store";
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

function signInPageLists(): Record<string, string[]> {
  const lists: Record<string, string[]> = {};
  for (const list of screen.queryAllByRole("list")) {
    const words = list.previousElementSibling?.textContent ?? "";
    lists[words] = within(list)
      .getAllByRole("listitem")
      .map((row) => row.querySelector("span")?.textContent ?? "");
  }
  return lists;
}

test("a lapsed tab's sign-in page says which writes signing in drops: a machine login code's lookup, and an upload whose file the tab could not store", async () => {
  const user = userEvent.setup();
  let signedIn = true;
  const spies = [
    spyOn(api, "getCredentialCapabilities").mockResolvedValue({
      dispatch_sign_in: false,
      machine_code_page: true,
    }),
    spyOn(api, "getMachineLogins").mockResolvedValue({ credentials: [] }),
  ];
  const lookup = spyOn(api, "lookupMachineCredential").mockImplementation(
    () => Promise.withResolvers<never>().promise
  );
  const app = renderApp({
    at: "/credentials/machine",
    whoAmI: async () => {
      if (!signedIn) throw new ApiError(401, { error: "unauthorized" });
      return { event_head: "0", kind: "user", login: "alice" };
    },
  });
  try {
    await user.click(await screen.findByLabelText("Code shown on the machine"));
    await user.paste("abcd1234");
    await user.click(screen.getByRole("button", { name: "Look up" }));
    await waitFor(() => expect(lookup).toHaveBeenCalledTimes(1));
    void aliceWrite(app.queryClient, [], "CORE-7 set to todo");
    const file = new File(["spec body"], "spec.md");
    spyOn(file, "arrayBuffer").mockRejectedValue(new DOMException("Gone.", "NotFoundError"));
    act(() => {
      void writesOf(app.queryClient)
        .run({
          detail: null,
          file,
          kind: plainWrite,
          label: "Upload of spec.md",
          method: "POST",
          presentation: "indicator",
          write: () => Promise.reject(new ApiError(413, { code: "TOO_LARGE", error: "too large" })),
        })
        .catch(() => undefined);
    });
    await waitFor(() =>
      expect(
        writesOf(app.queryClient)
          .rows()
          .map((row) => row.status)
      ).toEqual(["sending", "sending", "refused"])
    );
    expect(keptWrites()).toHaveLength(1);

    signedIn = false;
    await act(() => app.queryClient.invalidateQueries({ queryKey: ["whoami"] }));
    await screen.findByRole("link", { name: "Sign in with Google" });
    expect(signInPageLists()).toEqual({
      "Kept until you sign in again as alice:": ["CORE-7 set to todo"],
      "Signing in drops this. Check it after you sign in as alice, and do it again if needed:": [
        "Lookup of a machine login code",
        "Upload of spec.md — Not saved",
      ],
    });
    expect(
      within(screen.getByRole("region", { name: "Changes not kept" })).getAllByRole("listitem")
    ).toHaveLength(2);
  } finally {
    app.teardown();
    lookup.mockRestore();
    for (const spy of spies) spy.mockRestore();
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
