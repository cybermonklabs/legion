import { afterEach, beforeAll, expect, jest, spyOn, test } from "bun:test";
import type {
  ArtifactText,
  AuthenticatedUser,
  GraphReferences,
  HandoffBodies,
} from "@legion/contracts";
import type { Priority } from "@legion/contracts/dispatch-api-v2";
import { discardPendingEdits, readKeptRows } from "@legion/proof-editor/pending-store";
import { FRAGMENT_NAME } from "@legion/proof-editor/roots";
import { Y } from "@legion/proof-editor/testing";
import type { DocumentConnection } from "@legion/proof-editor/transport";
import { turn as realTurn } from "@legion/test-fixtures/fake-clock";
import { hashKey, QueryClient, QueryClientProvider } from "@tanstack/react-query";
import {
  act,
  // biome-ignore lint/style/noRestrictedImports: the bare pointer press below has no user-event form - `click` would also send the click this row proves the page has not had.
  fireEvent,
  render,
  renderHook,
  screen,
  waitFor,
  within,
} from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { type ReactNode, useRef, useState } from "react";
import { MemoryRouter } from "react-router-dom";
import { signOutItem } from "./__tests__/account-menu";
import { commentThreadPage } from "./__tests__/comment-fixture";
import { endAsAReload, planner } from "./__tests__/draft-matrix-fixture";
import { onFakeClock, onRealTurns, realClock, settle, tick } from "./__tests__/fake-clock";
import { afterFrameAndTasks } from "./__tests__/frames";
import { graphNode, referencedByPageAt } from "./__tests__/graph-fixture";
import { expectWords, pressHeld } from "./__tests__/held-press";
import { answerIssuePageReads } from "./__tests__/issue-page-reads";
import { noAnswer } from "./__tests__/kept-page";
import { keptWrites } from "./__tests__/kept-sends-harness";
import { lateEndings } from "./__tests__/late-endings";
import { prioritiesAnswer } from "./__tests__/priorities-answer";
import { recordedEditors, writeAtEnd } from "./__tests__/recorded-editors";
import {
  answerAgentStates,
  answerAskHandOns,
  answerIssuePatches,
  answerPriorityPatches,
  PRIORITY_TITLE_CHANGED,
} from "./__tests__/send-answers";
import { userOnFakeClock } from "./__tests__/user";
import { wholeText } from "./__tests__/whole-text";
import { ApiError, api, NetworkError } from "./api/client";
import { signedInLogin } from "./api/query-client";
import {
  aliceWrite,
  type OtherTab,
  otherTab,
  pageLoadedAgainFor,
  renderApp,
} from "./app-sign-out-fixture";
import { type LiveViews, liveViewsOf } from "./features/agent-view/live-views";
import { useDraftUpload } from "./features/artifacts/ArtifactUpload";
import { unsentDraftsOf } from "./features/conversation/unsent-drafts";
import { loadDocumentTransport } from "./features/doc/connection";
import { createEditor } from "./features/doc/editor";
import type { DocumentRuntimeValue } from "./features/doc/runtime";
import { answerDraft, setAnswerDraft } from "./features/inbox/answer-drafts";
import { mockAskReads, mockCommentThreadReads } from "./features/inbox/inbox-fixture";
import {
  handOnFromMenu,
  inboxIssue,
  mockIssueReads,
  mockPeople,
  widenToReadingPane,
} from "./features/inbox/inbox-page-fixture";
import { setReplyDraft, useReplyDraft } from "./features/inbox/reply-drafts";
import { useIssueComponents } from "./features/issue/useIssueComponents";
import { emulateChromiumFocusFixup } from "./features/issue-page/chromium-focus-fixup";
import { LIST_MORE_WORDS } from "./features/issue-page/details-leaves";
import { HandoffBodyLoader, handoffBodyKey } from "./features/issue-page/handoff-body-loader";
import { SHOW_MORE } from "./features/issue-page/show-more-fixture";
import { stubReads } from "./features/issue-page/slots/stage-fixtures";
import { issue, specArtifact } from "./features/margin/margin-fixture";
import { priorityPath } from "./features/priorities/priority-routes";
import { issuePageOf } from "./features/project/issue-page-fixture";
import { IssueReferencedBy } from "./features/refs/IssueReferencedBy";
import { ReferencedBy } from "./features/refs/ReferencedBy";
import { comments, ISSUE, REFERENCE } from "./features/refs/referenced-by-list-fixture";
import {
  type ReferencedByCount,
  type ReferencedByPage,
  referencedByWindow,
} from "./features/refs/referenced-by-pages";
import { ProjectsSection } from "./features/settings/ProjectsSection";
import { SAVE_BOUND_MS } from "./features/shell/save-before-reload";
import {
  OTHER_TABS_ANSWER_MS,
  SIGN_OUT_SETTLE_MS,
  type UnsentChange,
} from "./features/shell/sign-in-channel";
import { DOCUMENT_PLACE, holdKeysOfALostText } from "./features/shell/typing-hold";
import { quoteInto, quoteWaiting, useQuoteIntake } from "./features/threads/quote-reply";
import { DRAFT_KEPT_UNITS } from "./features/writes/draft-store";
import { SendStoppedError, stoppedWriteNote } from "./features/writes/keyed-write";
import { entryNames, readEntry } from "./features/writes/tab-storage";
import { writesOf } from "./features/writes/useWrites";
import { plainWrite } from "./features/writes/write-kind";
import { preloadRoute, routeAt } from "./route-loaders";
import "./features/agent-view/AgentConversationPage";
import "./features/margin/Margin";
import "./features/priorities/PriorityPage";
import { warmMarkdownRenderer } from "./features/refs/markdown-engine";

beforeAll(async () => {
  await warmMarkdownRenderer();
  await preloadRoute(routeAt("/"));
});

afterEach(() => {
  window.sessionStorage.removeItem("dispatch.agents.open:alice");
});

const about = (field: string, login: string) => expect.objectContaining({ [field]: login });

const change = (label: string, key = `key of ${label}`): UnsentChange => ({ key, label });

function asksBeforeLeaving(): boolean {
  const leaving = new Event("beforeunload", { cancelable: true });
  window.dispatchEvent(leaving);
  return leaving.defaultPrevented;
}

test("Sign out keeps the focus while the sign-out runs", async () => {
  const user = userEvent.setup();
  const answer = Promise.withResolvers<{ ok: true }>();
  const app = renderApp({
    logout: () => answer.promise,
    whoAmI: async () => ({ event_head: "0", kind: "user", login: "alice" }),
  });
  try {
    await screen.findByText(wholeText("Signed in as alice"));
    const button = await signOutItem(user);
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
    const signOut = await signOutItem(user);
    await user.click(signOut);
    const retry = within(await screen.findByRole("alert")).getByRole("button", { name: "Retry" });
    await waitFor(() => expect(screen.queryByRole("menu")).toBeNull());
    expect(document.activeElement).toBe(screen.getByRole("button", { name: "Dispatch" }));
    act(() => retry.focus());
    await user.keyboard("{Enter}");
    await waitFor(() => expect(app.logout).toHaveBeenCalledTimes(2));
    await afterFrameAndTasks();
    expect(retry).not.toBeInTheDocument();
    expect(document.activeElement).toBe(screen.getByRole("button", { name: "Dispatch" }));
  } finally {
    await act(async () => answer.resolve({ ok: true }));
    stopFixup();
    app.teardown();
  }
});

test("Retry of a refused sign-out says Signing out… while another tab is asked for its changes, and Retry again after the next refusal", async () => {
  jest.useFakeTimers();
  const user = userOnFakeClock();
  const app = renderApp({
    logout: () => Promise.reject(new ApiError(403, { error: "Not now." })),
    whoAmI: async () => ({ event_head: "0", kind: "user", login: "alice" }),
  });
  try {
    await screen.findByText(wholeText("Signed in as alice"));
    await user.click(await signOutItem(user));
    await screen.findByRole("alert");
    const silent = otherTab("tab-2", "silent");
    const told = (field: string) =>
      silent.told.some((message) => Reflect.has(Object(message), field));
    try {
      await onRealTurns(() => told("here"), "the page to know of the other tab");
      const retry = within(screen.getByRole("alert")).getByRole("button");
      expectWords(retry, { words: "Retry" });
      await user.click(retry);
      await onRealTurns(() => told("unsentOf"), "the page to ask what the other tab holds");
      expect(retry).toHaveAttribute("aria-disabled", "true");
      expectWords(retry, { words: "Signing out…" });
      expect(app.logout).toHaveBeenCalledTimes(1);

      await tick(OTHER_TABS_ANSWER_MS);
      await onRealTurns(() => app.logout.mock.calls.length === 2, "the second sign-out to be sent");
      const again = within(await screen.findByRole("alert")).getByRole("button");
      await waitFor(() => expect(again).not.toHaveAttribute("aria-disabled"));
      expectWords(again, { words: "Retry" });
    } finally {
      silent.close();
    }
  } finally {
    realClock();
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

    await user.click(await signOutItem(user));
    await waitFor(() => expect(app.logout).toHaveBeenCalledTimes(1));
    expect(app.asked).toHaveLength(1);
    await waitFor(() => expect(tab.told).toContainEqual(about("signingOut", "alice")));
    const made = attempts.length;
    await tick(2_500);
    expect(attempts).toHaveLength(made);
    expect(writesOf(app.queryClient).rows()).toHaveLength(3);
    expect(keptWrites()).toHaveLength(2);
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

test("a sign-out with no answer before a reload does not end the next session of the same person", async () => {
  jest.useFakeTimers();
  const user = userOnFakeClock();
  const logout: typeof api.logout = (bounds) => {
    bounds?.sent?.({ method: "POST", path: "/auth/logout" });
    return Promise.reject(new NetworkError("/auth/logout", new TypeError("Failed to fetch")));
  };
  const whoAmI = async () => ({ event_head: "0", kind: "user" as const, login: "alice" });
  const resent = spyOn(api, "send").mockImplementation(() => new Promise<never>(() => {}));
  let app = renderApp({ logout, whoAmI });
  try {
    await screen.findByText(wholeText("Signed in as alice"));
    await user.click(await signOutItem(user));
    await waitFor(() => expect(app.logout).toHaveBeenCalledTimes(1));

    endAsAReload(() => {
      app.teardown();
      writesOf(app.queryClient).clear();
    });
    app = renderApp({ logout, whoAmI });
    await screen.findByText(wholeText("Signed in as alice"));
    await tick(10_000);
    expect(resent).not.toHaveBeenCalled();
    expect(app.logout).not.toHaveBeenCalled();
    expect(writesOf(app.queryClient).rows()).toEqual([]);
  } finally {
    resent.mockRestore();
    realClock();
    app.teardown();
  }
});

// If this test fails because it is brittle, delete it.
test.each(lateEndings)(
  "a sign-out %s does not say the person is still signed in",
  async (_ending, { end, stopped }) => {
    jest.useFakeTimers();
    const user = userOnFakeClock();
    const app = renderApp({
      logout: () =>
        Promise.reject(new NetworkError("/auth/logout", new TypeError("Failed to fetch"))),
      whoAmI: async () => ({ event_head: "0", kind: "user", login: "alice" }),
    });
    try {
      await screen.findByText(wholeText("Signed in as alice"));
      await user.click(await signOutItem(user));
      await waitFor(() => expect(app.logout).toHaveBeenCalledTimes(1));
      await end(app.queryClient, app.logout);

      const alert = await screen.findByRole("alert");
      expect(alert.textContent).toBe(
        `${stoppedWriteNote("the sign-out", "made", {
          anew: "Every change is still here. Retry ends your session, or finds it ended, and signs you out here.",
          stopped,
        })} Retry`
      );
    } finally {
      realClock();
      app.teardown();
    }
  }
);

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
    await user.click(await signOutItem(user));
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

const ALICES_TITLE = "Alice's own plan";

function renderAppForAlice(options: Omit<Parameters<typeof renderApp>[0], "whoAmI"> = {}) {
  let answer: string | Error | undefined = "alice";
  const app = renderApp({
    ...options,
    whoAmI: async () => {
      if (answer === undefined) throw new ApiError(401, { error: "unauthorized" });
      if (typeof answer !== "string") throw answer;
      return { event_head: "0", kind: "user", login: answer };
    },
  });
  const tab = new BroadcastChannel("dispatch-sign-in");
  return {
    answerCheck: (next: string | Error) => {
      answer = next;
    },
    app,
    end: () => {
      tab.close();
      app.teardown();
    },
    signIn: (next: string | Error | undefined) => {
      answer = next;
      act(() => tab.postMessage(typeof next === "string" ? next : null));
    },
  };
}

async function issueReadByAlice(
  options: Pick<Parameters<typeof renderApp>[0], "documents" | "reloads"> = {}
) {
  const reads = [
    ...stubReads(),
    spyOn(api, "getIssue").mockResolvedValue({ ...issue, title: ALICES_TITLE }),
    spyOn(api, "getIssueEvents").mockResolvedValue([]),
    spyOn(api, "getIssueSubscribers").mockResolvedValue({ rows: [] }),
    spyOn(api, "listHandoffs").mockResolvedValue([]),
    spyOn(api, "listProjectArchitectureSources").mockResolvedValue([]),
    spyOn(api, "listComments").mockResolvedValue([]),
    spyOn(api, "listCommentThreads").mockResolvedValue(commentThreadPage([])),
    spyOn(api, "getArtifactWithVersions").mockResolvedValue(specArtifact),
  ];
  answerIssuePageReads((id) => (id === specArtifact.id ? specArtifact : undefined));
  const { answerCheck, app, end, signIn } = renderAppForAlice({
    ...options,
    at: `/issues/${issue.key}`,
  });
  const heading = await screen.findByRole("heading", { level: 1, name: ALICES_TITLE });
  return {
    answerCheck,
    app,
    end: () => {
      end();
      for (const read of reads) read.mockRestore();
    },
    heading,
    signIn,
  };
}

async function saveComponentsOf(client: QueryClient): Promise<() => void> {
  const patches = answerIssuePatches().mockReturnValue(Promise.withResolvers<never>().promise);
  const { result, unmount } = renderHook(() => useIssueComponents(issue), {
    wrapper: ({ children }: { children: ReactNode }) => (
      <QueryClientProvider client={client}>{children}</QueryClientProvider>
    ),
  });
  act(() => void result.current.submit({ ids: ["web"], mode: "explicit" }));
  await waitFor(() => expect(patches).toHaveBeenCalledTimes(1));
  return unmount;
}

async function expectBobSeesNothingOfAlices(): Promise<void> {
  await screen.findByText(wholeText("Signed in as bob"));
  await screen.findByText("Couldn't load this issue.");
  expect(screen.queryByText(ALICES_TITLE)).toBeNull();
}

for (const olderRead of [false, true]) {
  test(`an abandoned sign-out's Bob answer removes Alice's issue through an outage (older Alice read: ${olderRead})`, async () => {
    const { app, end } = await issueReadByAlice({ reloads: false });
    const signer = otherTab("tab-2");
    const bob = Promise.withResolvers<AuthenticatedUser>();
    const alice = Promise.withResolvers<AuthenticatedUser>();
    const page = app.queryClient;
    const attempts: string[] = [];
    try {
      await onRealTurns(
        () => signer.told.some((message) => Reflect.get(Object(message), "here") === true),
        "the other tab to hear this page"
      );
      jest.useFakeTimers();
      act(() => setAnswerDraft("ask-1", "Alice's unsent answer"));
      await act(async () => {
        void aliceWrite(page, attempts, "CORE-1 set to done");
        await realTurn();
      });
      await onRealTurns(() => attempts.length === 1, "Alice's write to start");
      signer.say({ signingOut: "alice" });
      await onRealTurns(
        () => writesOf(page).heldSignOut("alice") !== undefined,
        "Alice's write to wait for the other tab's sign-out"
      );
      const made = attempts.length;
      let checks = 0;
      spyOn(api, "whoAmI").mockImplementation(() => {
        checks += 1;
        if (olderRead && checks === 1) return alice.promise;
        if (checks === (olderRead ? 2 : 1)) return bob.promise;
        return Promise.reject(noAnswer());
      });
      if (olderRead) {
        act(() => void page.invalidateQueries({ queryKey: ["whoami"] }));
        await onRealTurns(() => checks === 1, "the older Alice check to start");
      }
      spyOn(api, "getIssue").mockRejectedValue(noAnswer());
      signer.close();
      await onRealTurns(
        () => checks === (olderRead ? 2 : 1),
        "the abandoned sign-out to ask who is signed in"
      );
      await act(async () => bob.resolve({ event_head: "9", kind: "user", login: "bob" }));
      await act(realTurn);
      await act(async () => alice.resolve({ event_head: "0", kind: "user", login: "alice" }));
      await act(() => page.invalidateQueries({ queryKey: ["whoami"] }));
      await act(() => page.invalidateQueries({ queryKey: ["issue"] }));
      await tick(0);
      await act(realTurn);

      expect(screen.queryByText(ALICES_TITLE) !== null).toBe(false);
      expect(screen.queryByText(wholeText("Signed in as alice")) !== null).toBe(false);
      expect(app.reload).toHaveBeenCalledTimes(1);
      expect(signedInLogin(page)).toBe("bob");
      expect(answerDraft("ask-1")).toBe("");
      expect(writesOf(page).rows()).toEqual([]);
      expect(keptWrites()).toEqual([]);
      expect(attempts).toHaveLength(made);
      expect(app.leavePrompts).toBe(0);
    } finally {
      signer.close();
      end();
      realClock();
    }
  });
}

test("an abandoned sign-out's NO_IDENTITY answer keeps Alice's issue hidden through an outage", async () => {
  const { app, end } = await issueReadByAlice({ reloads: false });
  const signer = otherTab("tab-2");
  const answer = Promise.withResolvers<AuthenticatedUser>();
  const page = app.queryClient;
  const attempts: string[] = [];
  try {
    await onRealTurns(
      () => signer.told.some((message) => Reflect.get(Object(message), "here") === true),
      "the other tab to hear this page"
    );
    jest.useFakeTimers();
    await act(async () => {
      void aliceWrite(page, attempts, "CORE-1 set to done");
      await realTurn();
    });
    await onRealTurns(() => attempts.length === 1, "Alice's write to start");
    signer.say({ signingOut: "alice" });
    await onRealTurns(
      () => writesOf(page).heldSignOut("alice") !== undefined,
      "Alice's write to wait for the other tab's sign-out"
    );
    let checks = 0;
    spyOn(api, "whoAmI").mockImplementation(() => {
      checks += 1;
      return checks === 1 ? answer.promise : Promise.reject(noAnswer());
    });
    signer.close();
    await onRealTurns(() => checks === 1, "the abandoned sign-out to check the session");
    await act(async () =>
      answer.reject(new ApiError(401, { code: "NO_IDENTITY", error: "Sign in" }))
    );
    await act(realTurn);
    await act(() => page.invalidateQueries({ queryKey: ["whoami"] }));
    await tick(0);
    await act(realTurn);

    expect(screen.queryByText(ALICES_TITLE) !== null).toBe(false);
    expect(screen.queryByRole("link", { name: "Sign in with Google" }) !== null).toBe(true);
    expect(writesOf(page).rows()).toEqual([]);
    expect(keptWrites()).toEqual([]);
    expect(attempts).toHaveLength(1);
    expect(app.reload).not.toHaveBeenCalled();
  } finally {
    signer.close();
    end();
    realClock();
  }
});

for (const next of ["bob", "signed out"] as const) {
  test(`an abandoned sign-out's late Alice answer cannot replace a newer ${next} answer`, async () => {
    const { app, end, signIn } = await issueReadByAlice({ reloads: false });
    const signer = otherTab("tab-2");
    const alice = Promise.withResolvers<AuthenticatedUser>();
    const page = app.queryClient;
    try {
      await onRealTurns(
        () => signer.told.some((message) => Reflect.get(Object(message), "here") === true),
        "the other tab to hear this page"
      );
      jest.useFakeTimers();
      signer.say({ signingOut: "alice" });
      await onRealTurns(
        () => writesOf(page).heldSignOut("alice") !== undefined,
        "this page to wait for the other tab's sign-out"
      );
      let checks = 0;
      spyOn(api, "whoAmI").mockImplementation(() => {
        checks += 1;
        if (checks === 1) return alice.promise;
        if (checks > 2) return Promise.reject(noAnswer());
        return next === "bob"
          ? Promise.resolve({ event_head: "9", kind: "user", login: "bob" })
          : Promise.reject(new ApiError(401, { code: "NO_IDENTITY", error: "Sign in" }));
      });
      signer.close();
      await onRealTurns(() => checks === 1, "the abandoned sign-out to start its Alice check");
      signIn(next === "bob" ? "bob" : undefined);
      await onRealTurns(
        () => checks === 2 && page.isFetching({ queryKey: ["whoami"] }) === 0,
        "the newer identity check to finish"
      );
      await act(async () => alice.resolve({ event_head: "0", kind: "user", login: "alice" }));
      await act(() => page.invalidateQueries({ queryKey: ["whoami"] }));
      await tick(SIGN_OUT_SETTLE_MS);
      await act(realTurn);

      expect(screen.queryByText(ALICES_TITLE) !== null).toBe(false);
      expect(screen.queryByText(wholeText("Signed in as alice")) !== null).toBe(false);
      expect(app.reload.mock.calls.length).toBe(next === "bob" ? 1 : 0);
      expect(screen.queryByRole("link", { name: "Sign in with Google" }) !== null).toBe(
        next === "signed out"
      );
      if (next === "bob") expect(signedInLogin(page)).toBe("bob");
    } finally {
      signer.close();
      end();
      realClock();
    }
  });
}

for (const cancelled of [1, 2]) {
  test(`an abandoned sign-out whose check ${cancelled} is cancelled holds Alice's writes until a check names her`, async () => {
    const { app, end } = await issueReadByAlice({ reloads: false });
    const signer = otherTab("tab-2");
    const given = Promise.withResolvers<AuthenticatedUser>();
    const confirmed = Promise.withResolvers<AuthenticatedUser>();
    const attempts: string[] = [];
    const page = app.queryClient;
    const held = () => writesOf(page).heldSignOut("alice") !== undefined;
    try {
      await onRealTurns(
        () => signer.told.some((message) => Reflect.get(Object(message), "here") === true),
        "the other tab to hear this page"
      );
      jest.useFakeTimers();
      await act(async () => {
        void aliceWrite(page, attempts, "CORE-1 set to done");
        await realTurn();
      });
      await onRealTurns(() => attempts.length === 1, "Alice's write to start");
      signer.say({ signingOut: "alice" });
      await onRealTurns(held, "Alice's write to wait for the other tab's sign-out");
      const made = attempts.length;
      let checks = 0;
      spyOn(api, "whoAmI").mockImplementation(() => {
        checks += 1;
        if (checks === cancelled) return given.promise;
        if (checks === cancelled + 1) return confirmed.promise;
        return Promise.resolve({ event_head: "0", kind: "user", login: "alice" });
      });
      signer.close();
      await onRealTurns(() => checks === 1, "the abandoned sign-out to ask who is signed in");
      await act(realTurn);
      if (cancelled === 2) {
        await tick(SIGN_OUT_SETTLE_MS);
        await onRealTurns(() => checks === 2, "the abandoned sign-out to ask a second time");
      }
      await act(() => page.cancelQueries({ queryKey: ["whoami"] }));
      await act(realTurn);
      expect(held()).toBe(true);
      expect(attempts).toHaveLength(made);

      await tick(SIGN_OUT_SETTLE_MS);
      await onRealTurns(() => checks === cancelled + 1, "the cancelled check to be asked again");
      expect(held()).toBe(true);
      expect(attempts).toHaveLength(made);

      await act(async () => confirmed.resolve({ event_head: "9", kind: "user", login: "alice" }));
      await act(realTurn);
      await tick(SIGN_OUT_SETTLE_MS);
      await onRealTurns(() => !held(), "the check that names Alice to let her writes go");
      await onRealTurns(() => attempts.length > made, "Alice's write to go out again", {
        each: () => {
          act(() => jest.advanceTimersByTime(100));
        },
      });
      expect(screen.queryByText(ALICES_TITLE) !== null).toBe(true);
      expect(app.reload).not.toHaveBeenCalled();
    } finally {
      signer.close();
      end();
      realClock();
    }
  });
}

test("another person signed in from another tab sees nothing of the issue the person before read, also while Dispatch cannot be reached", async () => {
  const { end, signIn } = await issueReadByAlice();
  try {
    spyOn(api, "getIssue").mockRejectedValue(noAnswer());
    signIn("bob");
    await expectBobSeesNothingOfAlices();
  } finally {
    end();
  }
});

test("another person sees nothing of the issue while a save of the person before is out", async () => {
  const { app, end, signIn } = await issueReadByAlice();
  const endSave = await saveComponentsOf(app.queryClient);
  try {
    spyOn(api, "getIssue").mockRejectedValue(noAnswer());
    signIn("bob");
    await expectBobSeesNothingOfAlices();
    expect(app.reload).toHaveBeenCalledTimes(1);
  } finally {
    endSave();
    end();
  }
});

test("another person sees no question of the person before in the Inbox while that person's hand-on of it is out", async () => {
  const narrow = widenToReadingPane();
  const { app, end, signIn } = renderAppForAlice();
  const question = "Does Alice ship it?";
  const asked = inboxIssue("ask-alice", "CORE-1", question);
  const bobsInbox = Promise.withResolvers<never>();
  const inbox = spyOn(api, "getInbox").mockImplementation(() =>
    signedInLogin(app.queryClient) === "alice" ? Promise.resolve([asked]) : bobsInbox.promise
  );
  const reads = [mockAskReads([asked]), mockCommentThreadReads([]), mockIssueReads(), mockPeople()];
  spyOn(api, "getIssueSubscribers").mockResolvedValue({ rows: [] });
  const handOns = answerAskHandOns().mockReturnValue(Promise.withResolvers<never>().promise);
  try {
    const pane = await screen.findByTestId("inbox-pane");
    await handOnFromMenu(userEvent.setup(), pane, "bob");
    await waitFor(() => expect(handOns).toHaveBeenCalledTimes(1));
    const made = inbox.mock.calls.length;

    signIn("bob");
    await screen.findByText(wholeText("Signed in as bob"));
    await waitFor(() => expect(inbox.mock.calls.length).toBeGreaterThan(made));
    await afterFrameAndTasks();
    expect(screen.queryAllByText(question)).toEqual([]);
    expect(JSON.stringify(app.queryClient.getQueriesData({}))).not.toContain(question);
    expect(app.reload).toHaveBeenCalledTimes(1);
  } finally {
    end();
    for (const read of reads) read.mockRestore();
    narrow();
  }
});

test("the page that loads for another person holds none of their keys for the document that the person before typed in", async () => {
  const stop = holdKeysOfALostText();
  let login = "alice";
  const app = renderApp({
    reloads: false,
    whoAmI: async () => ({ event_head: "0", kind: "user", login }),
  });
  const tab = new BroadcastChannel("dispatch-sign-in");
  const place = document.body.appendChild(document.createElement("section"));
  place.setAttribute(DOCUMENT_PLACE, "artifact-1");
  const text = place.appendChild(document.createElement("div"));
  text.className = "ProseMirror";
  text.contentEditable = "true";
  text.tabIndex = 0;
  try {
    await screen.findByText(wholeText("Signed in as alice"));
    text.focus();
    login = "bob";
    act(() => tab.postMessage("bob"));
    await waitFor(() => expect(app.reload).toHaveBeenCalledTimes(1));
    window.dispatchEvent(new Event("pagehide"));
    expect(window.sessionStorage.getItem("dispatch.typing-hold")).toBeNull();
  } finally {
    window.dispatchEvent(new Event("pageshow"));
    stop();
    place.remove();
    window.sessionStorage.clear();
    tab.close();
    app.teardown();
  }
});

test("another person's page holds nothing that a read of the person before answers after the change", async () => {
  const { app, end, signIn } = await issueReadByAlice();
  const answer = Promise.withResolvers<HandoffBodies>();
  const bodies = spyOn(api, "getHandoffBodies").mockReturnValue(answer.promise);
  const alices = app.queryClient;
  const loader = new HandoffBodyLoader(issue.key, alices);
  try {
    loader.band(["handoff-1"]);
    loader.landed();
    expect(bodies).toHaveBeenCalledTimes(1);

    spyOn(api, "getIssue").mockRejectedValue(noAnswer());
    signIn("bob");
    await expectBobSeesNothingOfAlices();
    loader.close();
    const late = { body: "Alice's handoff", id: "handoff-1" };
    await act(async () => answer.resolve({ bodies: [late], left: [] }));
    expect(alices.getQueryData<unknown>(handoffBodyKey(late.id))).toEqual(late);
    expect(app.queryClient.getQueryData(handoffBodyKey(late.id))).toBeUndefined();
    expect(app.reload).toHaveBeenCalledTimes(1);
  } finally {
    end();
    bodies.mockRestore();
  }
});

test("another person who signs in after the session ended sees nothing of the issue, with a save of the person before out", async () => {
  const { app, end, signIn } = await issueReadByAlice();
  const endSave = await saveComponentsOf(app.queryClient);
  try {
    signIn(undefined);
    await screen.findByRole("link", { name: "Sign in with Google" });
    expect(app.reload).not.toHaveBeenCalled();

    spyOn(api, "getIssue").mockRejectedValue(noAnswer());
    signIn("bob");
    await expectBobSeesNothingOfAlices();
    expect(app.reload).toHaveBeenCalledTimes(1);
  } finally {
    endSave();
    end();
  }
});

test("the same person who signs in again keeps the page and the unsent words, also after the session ended", async () => {
  const { app, end, heading, signIn } = await issueReadByAlice();
  const page = app.queryClient;
  const words = "Alice's unsent answer";
  try {
    act(() => setAnswerDraft("ask-1", words));
    const whoAmI = spyOn(api, "whoAmI");
    const asked = whoAmI.mock.calls.length;
    signIn("alice");
    await waitFor(() => expect(whoAmI.mock.calls.length).toBeGreaterThan(asked));
    await waitFor(() => expect(page.isFetching({ queryKey: ["whoami"] })).toBe(0));
    expect(screen.getByRole("heading", { level: 1, name: ALICES_TITLE })).toBe(heading);
    expect(answerDraft("ask-1")).toBe(words);

    signIn(undefined);
    await screen.findByRole("link", { name: "Sign in with Google" });
    signIn("alice");
    await screen.findByRole("heading", { level: 1, name: ALICES_TITLE });
    expect(answerDraft("ask-1")).toBe(words);
    expect(app.reload).not.toHaveBeenCalled();
  } finally {
    end();
  }
});

async function checkEnds(client: QueryClient, ask: () => void): Promise<void> {
  const whoAmI = spyOn(api, "whoAmI");
  const asked = whoAmI.mock.calls.length;
  ask();
  await waitFor(() => expect(whoAmI.mock.calls.length).toBeGreaterThan(asked));
  await waitFor(() => expect(client.isFetching({ queryKey: ["whoami"] })).toBe(0));
  await afterFrameAndTasks();
}

const ended = () => new ApiError(401, { error: "unauthorized" });
const forbidden = () => new ApiError(403, { error: "not now" });
const offline = () => new NetworkError("/auth/whoami", new TypeError("Failed to fetch"));

for (const [what, checks] of [
  ["a 503", [ended, noAnswer]],
  ["no network", [ended, offline]],
  ["a 503, where a 403 came before the 401", [forbidden, ended, noAnswer]],
] as const) {
  test(`a session that ended stays ended through a sign-in check with ${what}, until its person signs in again`, async () => {
    const { app, end, signIn } = await issueReadByAlice();
    const page = app.queryClient;
    const words = "Alice's unsent answer";
    const attempts: string[] = [];
    try {
      await waitFor(() => expect(document.title).toContain(ALICES_TITLE));
      act(() => setAnswerDraft("ask-1", words));
      void aliceWrite(page, attempts, "CORE-1 set to done");
      await waitFor(() => expect(attempts).toHaveLength(1));
      for (const check of checks) await checkEnds(page, () => signIn(check()));

      expect(screen.getByRole("link", { name: "Sign in with Google" })).toBeInTheDocument();
      expect(screen.queryByText(ALICES_TITLE)).toBeNull();
      expect(document.title).toBe("Dispatch");
      expect(
        writesOf(page)
          .rows()
          .map((row) => row.status)
      ).toEqual(["queued"]);
      expect(attempts).toHaveLength(1);

      signIn("alice");
      await screen.findByRole("heading", { level: 1, name: ALICES_TITLE });
      expect(answerDraft("ask-1")).toBe(words);
      await waitFor(() => expect(attempts).toHaveLength(2));
      expect(app.reload).not.toHaveBeenCalled();
    } finally {
      end();
    }
  });
}

test("another person who signs in after an ended session and a check with no answer gets a page of their own, by one reload", async () => {
  const { app, end, signIn } = await issueReadByAlice();
  const page = app.queryClient;
  const attempts: string[] = [];
  try {
    void aliceWrite(page, attempts, "CORE-1 set to done");
    await waitFor(() => expect(attempts).toHaveLength(1));
    await checkEnds(page, () => signIn(undefined));
    await checkEnds(page, () => signIn(noAnswer()));
    expect(app.reload).not.toHaveBeenCalled();

    spyOn(api, "getIssue").mockRejectedValue(noAnswer());
    signIn("bob");
    await expectBobSeesNothingOfAlices();
    expect(attempts).toHaveLength(1);
    expect(keptWrites()).toEqual([]);
    expect(app.reload).toHaveBeenCalledTimes(1);
  } finally {
    end();
  }
});

async function checkUnanswered(ask: () => void): Promise<() => number> {
  const whoAmI = spyOn(api, "whoAmI");
  const asked = whoAmI.mock.calls.length;
  ask();
  await onRealTurns(() => whoAmI.mock.calls.length > asked, "the check to be asked");
  await act(settle);
  return () => whoAmI.mock.calls.length;
}

const SIGN_IN_NEWS = {
  "another tab": (_page: QueryClient, signIn: (next: Error) => void) => signIn(noAnswer()),
  "Dispatch's answer to a save": (page: QueryClient) => {
    void writesOf(page)
      .run({
        detail: null,
        kind: plainWrite,
        label: "CORE-1 set to done",
        method: "PATCH",
        presentation: "indicator",
        write: () =>
          Promise.reject(new ApiError(409, { code: "LOGIN_CHANGED", error: "signed in as bob" })),
      })
      .catch(() => undefined);
  },
};

for (const [news, who, becomes] of [
  ["another tab", "bob", "becomes the page of the person who signed in, by one reload"],
  ["another tab", "alice", "stays, with the unsent words, where the same person is signed in"],
  [
    "Dispatch's answer to a save",
    "bob",
    "becomes the page of the person who signed in, by one reload",
  ],
] as const) {
  test(`a page told of a sign-in by ${news}, whose check got no answer, asks again by itself, and ${becomes}`, async () => {
    const { answerCheck, app, end, signIn } = await issueReadByAlice();
    const words = "Alice's unsent answer";
    try {
      act(() => setAnswerDraft("ask-1", words));
      jest.useFakeTimers();
      answerCheck(noAnswer());
      const checks = await checkUnanswered(() =>
        act(() => SIGN_IN_NEWS[news](app.queryClient, signIn))
      );
      const asked = checks();
      await tick(30_000);
      expect(checks()).toBe(asked + 3);
      expect(screen.getByRole("heading", { level: 1, name: ALICES_TITLE })).toBeInTheDocument();
      expect(app.reload).not.toHaveBeenCalled();

      answerCheck(who);
      await tick(10_000);
      if (who === "alice") {
        await tick(60_000);
        expect(checks()).toBe(asked + 4);
        expect(screen.getByRole("heading", { level: 1, name: ALICES_TITLE })).toBeInTheDocument();
        expect(answerDraft("ask-1")).toBe(words);
        expect(app.reload).not.toHaveBeenCalled();
        return;
      }
      await onRealTurns(() => app.reload.mock.calls.length > 0, "the page to ask for its reload");
      realClock();
      await screen.findByText(wholeText("Signed in as bob"));
      expect(answerDraft("ask-1")).toBe("");
      expect(app.reload).toHaveBeenCalledTimes(1);
    } finally {
      jest.useRealTimers();
      end();
    }
  });
}

test("a page whose session ended asks nothing by itself, also after a check with no answer", async () => {
  const { app, end, signIn } = await issueReadByAlice();
  try {
    await checkEnds(app.queryClient, () => signIn(undefined));
    jest.useFakeTimers();
    const checks = await checkUnanswered(() => signIn(noAnswer()));
    const asked = checks();
    await tick(60_000);
    expect(checks()).toBe(asked);
    expect(screen.getByRole("link", { name: "Sign in with Google" })).toBeInTheDocument();
  } finally {
    realClock();
    end();
  }
});

test("a page that was told of no sign-in asks nothing by itself after a check with no answer", async () => {
  const { answerCheck, app, end } = await issueReadByAlice();
  const check = () => act(() => void app.queryClient.invalidateQueries({ queryKey: ["whoami"] }));
  try {
    await checkEnds(app.queryClient, check);
    jest.useFakeTimers();
    answerCheck(noAnswer());
    const checks = await checkUnanswered(check);
    const asked = checks();
    await tick(60_000);
    expect(checks()).toBe(asked);
    expect(screen.getByRole("heading", { level: 1, name: ALICES_TITLE })).toBeInTheDocument();
  } finally {
    realClock();
    end();
  }
});

test("a sign-in page stays as it is while the check is asked again and gets no answer", async () => {
  let check = (): Promise<never> => Promise.reject(ended());
  const app = renderApp({ whoAmI: () => check() });
  try {
    const link = await screen.findByRole("link", { name: "Sign in with Google" });
    const answer = Promise.withResolvers<never>();
    check = () => answer.promise;
    act(() => void app.queryClient.invalidateQueries({ queryKey: ["whoami"] }));
    await waitFor(() => expect(app.queryClient.isFetching({ queryKey: ["whoami"] })).toBe(1));
    expect(screen.getByRole("link", { name: "Sign in with Google" })).toBe(link);

    await act(async () => answer.reject(noAnswer()));
    await waitFor(() => expect(app.queryClient.isFetching({ queryKey: ["whoami"] })).toBe(0));
    expect(screen.getByRole("link", { name: "Sign in with Google" })).toBe(link);
  } finally {
    app.teardown();
  }
});

test("the moved page keeps the address that the 401 named, through a check with no answer", async () => {
  const canonical = "https://new.example.test";
  const moved = { error: "sign in", former: true, origins: [canonical] };
  let refusal = new ApiError(401, moved);
  const app = renderApp({ whoAmI: () => Promise.reject(refusal) });
  try {
    await screen.findByRole("link", { name: canonical });
    refusal = noAnswer();
    await checkEnds(app.queryClient, () =>
      act(() => void app.queryClient.invalidateQueries({ queryKey: ["whoami"] }))
    );
    expect(screen.getByRole("link", { name: canonical })).toHaveAttribute("href", canonical);
  } finally {
    app.teardown();
  }
});

test("another person is asked nothing about the words and the writes of the person before, and sends none of them", async () => {
  jest.useFakeTimers();
  let login = "alice";
  const app = renderApp({ whoAmI: async () => ({ event_head: "0", kind: "user", login }) });
  const tab = new BroadcastChannel("dispatch-sign-in");
  try {
    await screen.findByText(wholeText("Signed in as alice"));
    const attempts: string[] = [];
    void aliceWrite(app.queryClient, attempts, "CORE-1 set to done");
    void aliceWrite(app.queryClient, attempts, "CORE-2 set to done", true);
    act(() => setAnswerDraft("ask-1", "x".repeat(DRAFT_KEPT_UNITS + 1)));
    await waitFor(() => expect(writesOf(app.queryClient).rows()).toHaveLength(2));
    expect(keptWrites()).toHaveLength(2);
    expect(asksBeforeLeaving()).toBe(true);
    const patches = answerIssuePatches();

    login = "bob";
    act(() => tab.postMessage("bob"));
    await pageLoadedAgainFor("bob");
    expect(app.leavePrompts).toBe(0);
    expect(keptWrites()).toEqual([]);
    expect(writesOf(app.queryClient).rows()).toEqual([]);
    const made = attempts.length;
    const whoAmI = spyOn(api, "whoAmI");
    const asked = whoAmI.mock.calls.length;
    act(() => tab.postMessage("bob"));
    await onRealTurns(
      () => whoAmI.mock.calls.length > asked,
      "the loaded page to ask again who is signed in"
    );
    await tick(2_500);
    expect(attempts).toHaveLength(made);
    expect(patches).not.toHaveBeenCalled();
    expect(app.reload).toHaveBeenCalledTimes(1);
  } finally {
    realClock();
    tab.close();
    app.teardown();
  }
});

test("a page that waits for its reload draws nobody's page, asks for no second one, and offers Reload once it stays", async () => {
  jest.useFakeTimers();
  const user = userOnFakeClock();
  let login = "alice";
  const app = renderApp({
    reloads: false,
    whoAmI: async () => ({ event_head: "0", kind: "user", login }),
  });
  const tab = new BroadcastChannel("dispatch-sign-in");
  try {
    await screen.findByText(wholeText("Signed in as alice"));
    await onRealTurns(
      () => document.title === "Inbox · Dispatch",
      "alice's page to name the browser tab"
    );
    const reads = spyOn(api, "getInbox").mock.calls.length;
    const whoAmI = spyOn(api, "whoAmI");
    for (const next of ["bob", "carol", "alice"]) {
      login = next;
      const asked = whoAmI.mock.calls.length;
      act(() => tab.postMessage(next));
      await onRealTurns(
        () => whoAmI.mock.calls.length > asked,
        `the page to ask who is signed in, for ${next}`
      );
      await act(realTurn);
      expect(screen.getByRole("status", { name: "Loading Dispatch" })).toBeInTheDocument();
      expect(screen.queryByText(/^Signed in as/)).toBeNull();
      expect(document.title).toBe("Dispatch");
      expect(app.reload).toHaveBeenCalledTimes(1);
    }

    await tick(SAVE_BOUND_MS);
    expect(screen.getByRole("heading", { level: 1 })).toHaveTextContent(
      "Another person signed in."
    );
    expect(app.reload).toHaveBeenCalledTimes(1);
    await user.click(screen.getByRole("button", { name: "Reload" }));
    expect(app.reload).toHaveBeenCalledTimes(2);
    expect(spyOn(api, "getInbox")).toHaveBeenCalledTimes(reads);
  } finally {
    realClock();
    tab.close();
    app.teardown();
  }
});

const FAST: Priority = {
  description: "Builds end before the coffee does.",
  id: "fast",
  made_at: "2026-11-10T09:00:00Z",
  made_by: { id: "alice", kind: "user" },
  owner: "Build team",
  rank: "n",
  state: "live",
  title: "Fast builds",
};

async function priorityReadByAlice() {
  const editors = recordedEditors();
  const work = {
    by_status: null,
    claimed: 0,
    closed_last_7_days: 0,
    newest_event_at: null,
    open_asks: 0,
  };
  const list = spyOn(api, "listPriorities").mockResolvedValue(
    prioritiesAnswer([{ ...FAST, work }])
  );
  const reads = [
    list,
    spyOn(api, "listIssuePage").mockImplementation(async (options) => issuePageOf([], options)),
    spyOn(api, "listPriorityActs").mockResolvedValue({
      items: [],
      limit: 200,
      offset: 0,
      total: 0,
    }),
  ];
  const patches = answerPriorityPatches().mockResolvedValue(FAST);
  const { app, end, signIn } = renderAppForAlice({
    at: priorityPath(FAST.id),
    documents: editors.runtime,
  });
  const { handle: description } = await editors.named("Description");
  const user = userEvent.setup({ delay: null });
  return {
    app,
    end: () => {
      end();
      for (const read of reads) read.mockRestore();
    },
    list,
    patches,
    signIn,
    typeIn: {
      description: async () => act(() => writeAtEnd(description, " Alice's words.")),
      owner: async () => {
        await user.click(screen.getByRole("button", { name: `Owner ${FAST.owner}` }));
        await user.type(screen.getByRole("combobox", { name: "Owner" }), " and Alice");
      },
      title: async () => {
        await user.click(screen.getByRole("heading", { level: 1 }));
        await user.type(screen.getByRole("textbox", { name: "Title" }), ", Alice's words");
      },
    },
    user,
  };
}

for (const box of ["title", "owner", "description"] as const) {
  test(`another person's sign-in neither sends nor keeps the unsaved words in a priority's ${box}`, async () => {
    const { app, end, patches, signIn, typeIn } = await priorityReadByAlice();
    const alices = writesOf(app.queryClient);
    try {
      await onFakeClock(typeIn[box]);
      signIn("bob");
      await screen.findByText(wholeText("Signed in as bob"));
      expect(patches).not.toHaveBeenCalled();
      expect(alices.rows()).toEqual([]);
      expect(keptWrites()).toEqual([]);
      expect(app.reload).toHaveBeenCalledTimes(1);
    } finally {
      end();
    }
  });
}

test("another person's sign-in keeps nothing of the words typed over a title that was refused", async () => {
  const { app, end, list, patches, signIn, typeIn, user } = await priorityReadByAlice();
  const alices = writesOf(app.queryClient);
  try {
    list.mockReturnValue(Promise.withResolvers<never>().promise);
    patches.mockRejectedValueOnce(PRIORITY_TITLE_CHANGED);
    await onFakeClock(async () => {
      await typeIn.title();
      await user.tab();
      await act(settle);
      expect(alices.rows()).toMatchObject([{ claimed: true, status: "refused" }]);
      await typeIn.title();
    });
    signIn("bob");
    await screen.findByText(wholeText("Signed in as bob"));
    expect(alices.rows()).toEqual([]);
    expect(keptWrites()).toEqual([]);
    expect(patches).toHaveBeenCalledTimes(1);
    expect(app.reload).toHaveBeenCalledTimes(1);
  } finally {
    end();
  }
});

test("the unsaved words in a box when the session ends are sent as their writer's once they sign in again", async () => {
  const { app, end, patches, signIn, typeIn } = await priorityReadByAlice();
  try {
    await onFakeClock(typeIn.owner);
    signIn(undefined);
    await screen.findByRole("link", { name: "Sign in with Google" });
    expect(patches).not.toHaveBeenCalled();

    signIn("alice");
    await waitFor(() => expect(patches).toHaveBeenCalledTimes(1));
    expect(patches.mock.calls[0]).toEqual([
      FAST.id,
      { owner: `${FAST.owner} and Alice` },
      expect.objectContaining({ login: "alice" }),
    ]);
    await waitFor(() => expect(keptWrites()).toEqual([]));
    expect(app.reload).not.toHaveBeenCalled();
  } finally {
    end();
  }
});

test("the unsaved words in a box when the session ends go once another person signs in", async () => {
  const { app, end, patches, signIn, typeIn } = await priorityReadByAlice();
  try {
    await onFakeClock(typeIn.owner);
    signIn(undefined);
    await screen.findByRole("link", { name: "Sign in with Google" });
    expect(keptWrites()).toHaveLength(1);

    signIn("bob");
    await screen.findByText(wholeText("Signed in as bob"));
    expect(patches).not.toHaveBeenCalled();
    expect(keptWrites()).toEqual([]);
    expect(app.reload).toHaveBeenCalledTimes(1);
  } finally {
    end();
  }
});

for (const when of [
  "another person signs in",
  "the session ends and another person signs in",
  "its person signs out and no sign-in check is answered",
] as const) {
  const signsOut = when.startsWith("its person");
  test(`an upload that still reads what it replaces is neither sent nor kept once ${when}`, async () => {
    const { app, end, signIn } = renderAppForAlice();
    const alices = app.queryClient;
    const replaced = Promise.withResolvers<ArtifactText>();
    const base = spyOn(api, "ownerArtifactText").mockReturnValue(replaced.promise);
    const uploads = spyOn(api, "uploadArtifact").mockReturnValue(
      Promise.withResolvers<never>().promise
    );
    const { result, unmount } = renderHook(() => useDraftUpload(() => {}), {
      wrapper: ({ children }: { children: ReactNode }) => (
        <QueryClientProvider client={alices}>{children}</QueryClientProvider>
      ),
    });
    try {
      await screen.findByText(wholeText("Signed in as alice"));
      const plan = new File(["Alice's plan"], "plan.md", { type: "text/markdown" });
      act(() => result.current.take([plan], { issue: issue.key }));
      expect(base).toHaveBeenCalledTimes(1);
      if (signsOut) {
        signIn(noAnswer());
        const user = userEvent.setup();
        await user.click(await signOutItem(user));
        await waitFor(() => expect(signedInLogin(alices)).toBeUndefined());
      } else {
        if (when.startsWith("the session")) {
          signIn(undefined);
          await screen.findByRole("link", { name: "Sign in with Google" });
        }
        signIn("bob");
        await screen.findByText(wholeText("Signed in as bob"));
      }

      await act(async () =>
        replaced.resolve({ markdown: "", token: "sha256:plan", unsettled: false, version: 1 })
      );
      await waitFor(() =>
        expect(uploads.mock.calls.length > 0 || result.current.error !== null).toBe(true)
      );
      expect(uploads).not.toHaveBeenCalled();
      expect(result.current.error).toBeInstanceOf(SendStoppedError);
      expect(writesOf(alices).rows()).toEqual([]);
      expect(keptWrites()).toEqual([]);
      expect(app.reload).toHaveBeenCalledTimes(signsOut ? 0 : 1);
    } finally {
      unmount();
      end();
      base.mockRestore();
      uploads.mockRestore();
    }
  });
}

for (const when of [
  "another person signs in",
  "the session ends and another person signs in",
] as const) {
  test(`a setting's save that waits for the one before is not sent once ${when}, nor by its Retry`, async () => {
    const { app, end, signIn } = renderAppForAlice();
    const alices = app.queryClient;
    const user = userEvent.setup();
    spyOn(api, "listProjects").mockResolvedValue([
      {
        created_at: "2026-09-01T00:00:00Z",
        gated_steps: [],
        key: "CORE",
        name: "Core",
        open_asks: 0,
        proven_sessions: false,
      },
    ]);
    const defaults = spyOn(api, "listProjectDefaultAssignees").mockResolvedValue([]);
    const saves = spyOn(api, "patchProject").mockReturnValue(
      Promise.withResolvers<never>().promise
    );
    const view = render(
      <QueryClientProvider client={alices}>
        <ProjectsSection />
      </QueryClientProvider>
    );
    const settings = within(view.container);
    const sent = () => saves.mock.calls.map(([, { default_repository: repo }]) => repo);
    const refusals = () => settings.queryAllByRole("button", { name: "Retry" });
    try {
      await screen.findByText(wholeText("Signed in as alice"));
      const box = await settings.findByRole("textbox", { name: "Default repository of CORE" });
      for (const repo of ["alice/one", "alice/two"]) {
        await user.clear(box);
        await user.type(box, repo);
        await user.click(
          settings.getByRole("button", { name: "Save the default repository of CORE" })
        );
      }
      expect(sent()).toEqual(["alice/one"]);
      expect(alices.isMutating()).toBe(2);
      if (when.startsWith("the session")) {
        signIn(undefined);
        await screen.findByRole("link", { name: "Sign in with Google" });
      }
      signIn("bob");
      await screen.findByText(wholeText("Signed in as bob"));

      await waitFor(() => expect(sent().length > 1 || refusals().length > 0).toBe(true));
      expect(sent()).toEqual(["alice/one"]);
      const [retry] = refusals();
      if (retry === undefined) throw new Error("the stopped save offers no Retry");
      await user.click(retry);
      await afterFrameAndTasks();
      expect(sent()).toEqual(["alice/one"]);
      expect(writesOf(alices).rows()).toEqual([]);
      expect(app.reload).toHaveBeenCalledTimes(1);
    } finally {
      view.unmount();
      end();
      defaults.mockRestore();
      saves.mockRestore();
    }
  });
}

test("a sign-out that still waits for another tab asks the next person nothing, and does not sign them out", async () => {
  jest.useFakeTimers();
  const user = userOnFakeClock();
  const { app, end, signIn } = renderAppForAlice({ reloads: false });
  const silent = otherTab("tab-2", "silent");
  const told = (field: string, value: unknown) =>
    silent.told.some((message) => Reflect.get(Object(message), field) === value);
  try {
    await screen.findByText(wholeText("Signed in as alice"));
    await onRealTurns(() => told("here", true), "the page to know of the other tab");
    await user.click(await signOutItem(user));
    await onRealTurns(() => told("unsentOf", "alice"), "the page to ask what the other tab holds");
    signIn("bob");
    await onRealTurns(() => app.reload.mock.calls.length > 0, "the page to ask for its reload");

    await tick(OTHER_TABS_ANSWER_MS);
    for (let turn = 0; turn < 5; turn += 1) await act(realTurn);
    expect(app.asked).toEqual([]);
    expect(app.logout).not.toHaveBeenCalled();
    expect(told("signingOut", "alice")).toBe(false);
  } finally {
    realClock();
    silent.close();
    end();
  }
});

function stubNavigator(name: "locks" | "serviceWorker", value: unknown): () => void {
  const own = Object.getOwnPropertyDescriptor(navigator, name);
  Object.defineProperty(navigator, name, { configurable: true, value });
  return () => {
    if (own === undefined) Reflect.deleteProperty(navigator, name);
    else Object.defineProperty(navigator, name, own);
  };
}

test("a sign-out that still cleans up this browser's notifications does not sign the next person out", async () => {
  const cleaned = Promise.withResolvers<void>();
  const restores = [
    stubNavigator("serviceWorker", {}),
    stubNavigator("locks", {
      request: async (_name: string, run: () => Promise<unknown>) => {
        await cleaned.promise;
        return run();
      },
    }),
  ];
  const { app, end, signIn } = renderAppForAlice({ reloads: false });
  try {
    await screen.findByText(wholeText("Signed in as alice"));
    const user = userEvent.setup();
    await user.click(await signOutItem(user));
    await screen.findByRole("menuitem", { name: "Signing out…" });
    signIn("bob");
    await waitFor(() => expect(app.reload).toHaveBeenCalledTimes(1));
    await act(async () => cleaned.resolve());
    for (let turn = 0; turn < 5; turn += 1) await act(realTurn);
    expect(app.logout).not.toHaveBeenCalled();
  } finally {
    cleaned.resolve();
    for (const restore of restores) restore();
    end();
  }
});

test("a page that waits for its reload opens no document again, and the unconfirmed edit stays its writer's", async () => {
  const connections: DocumentConnection[] = [];
  const documents: DocumentRuntimeValue = {
    createEditor,
    loadTransport: async () => {
      const connect = await loadDocumentTransport();
      return (artifactId, callbacks) => {
        const connection = connect(artifactId, callbacks);
        connections.push(connection);
        return connection;
      };
    },
  };
  const { app, end, signIn } = await issueReadByAlice({ documents, reloads: false });
  const opened = () => app.sockets.sockets.filter((socket) => socket.url.includes("/ws/doc/"));
  const lose = () => act(() => opened().at(-1)?.drop());
  const keptFor = async (login: string) => (await readKeptRows(specArtifact.id, login)).length;
  try {
    await waitFor(() => expect(opened()).toHaveLength(1));
    act(() => {
      const paragraph = new Y.XmlElement("paragraph");
      paragraph.insert(0, [new Y.XmlText("Alice's edit")]);
      connections[0]?.doc.getXmlFragment(FRAGMENT_NAME).insert(0, [paragraph]);
    });
    await waitFor(async () => expect(await keptFor("alice")).toBe(1));

    jest.useFakeTimers();
    lose();
    await tick(5_000);
    expect(opened()).toHaveLength(2);

    lose();
    signIn("bob");
    await onRealTurns(() => app.reload.mock.calls.length > 0, "the page to ask for its reload");
    await tick(60_000);
    expect(screen.getByRole("button", { name: "Reload" })).toBeInTheDocument();
    expect(opened()).toHaveLength(2);
    expect(connections).toHaveLength(1);
    realClock();
    expect(await keptFor("alice")).toBe(1);
    expect(await keptFor("bob")).toBe(0);
  } finally {
    jest.useRealTimers();
    end();
    await discardPendingEdits(
      (await readKeptRows(specArtifact.id, "alice")).map((kept) => kept.key)
    );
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
    const bobs = unsentDraftsOf(app.queryClient);
    expect(bobs.read("composer")).toBeUndefined();
    expect(bobs.readAway("composer", null)).toBeUndefined();
    expect(answerDraft("ask-1")).toBe("");
    expect(reply.result.current[0].text).toBe("");
  } finally {
    reply.unmount();
    tab.close();
    app.teardown();
  }
});

const DOCUMENT_REFERENCE = "dispatch://CORE-3/artifact/notes-md";

function ReferenceLists(): ReactNode {
  const [pages] = useState(() => ({ window: referencedByWindow(), words: LIST_MORE_WORDS }));
  const retried = useRef(false);
  return (
    <>
      <div data-testid="header-references">
        <IssueReferencedBy reference={REFERENCE} />
      </div>
      <div data-testid="details-references">
        <IssueReferencedBy pages={pages} reference={REFERENCE} retried={retried} />
      </div>
      <div data-testid="document-references">
        <ReferencedBy reference={DOCUMENT_REFERENCE} />
      </div>
    </>
  );
}

test("the references opened in the same client after a sign-out show nothing that the person before read, nor their failed page", async () => {
  const user = userEvent.setup();
  let login = "alice";
  let signedIn = true;
  const aliceRows = comments(1, 45);
  const bobRows = comments(101, 103);
  const document = graphNode({
    id: "CORE-3/notes-md",
    issue_key: "CORE-3",
    kind: "artifact",
    project: "CORE",
    ref: DOCUMENT_REFERENCE,
  });
  const bobPage = Promise.withResolvers<ReferencedByPage>();
  const bobCount = Promise.withResolvers<ReferencedByCount>();
  const bobWhole = Promise.withResolvers<GraphReferences>();
  const pageReads: string[] = [];
  const reads = [
    spyOn(api, "getReferencedByPage").mockImplementation((query) => {
      pageReads.push(`${login} ${query.surface} ${query.offset ?? 0}`);
      if (login === "bob") return bobPage.promise;
      return query.offset === 40
        ? Promise.reject(new Error("the last page is down"))
        : Promise.resolve(referencedByPageAt(ISSUE, aliceRows, query.offset));
    }),
    spyOn(api, "getReferencedByCount").mockImplementation(() =>
      login === "alice" ? Promise.resolve({ count: 45 }) : bobCount.promise
    ),
    spyOn(api, "getReferences").mockImplementation(() =>
      login === "alice"
        ? Promise.resolve({ edges: aliceRows.slice(0, 1), node: document })
        : bobWhole.promise
    ),
    spyOn(api, "getComment").mockImplementation(() => new Promise<never>(() => {})),
  ];
  const queryClient = new QueryClient({
    defaultOptions: { queries: { retry: false, staleTime: Number.POSITIVE_INFINITY } },
  });
  const app = renderApp({
    queryClient,
    logout: async () => {
      signedIn = false;
      return { ok: true };
    },
    whoAmI: async () => {
      if (!signedIn) throw new ApiError(401, { code: "NO_IDENTITY", error: "unauthorized" });
      return { event_head: "0", kind: "user", login: "alice" };
    },
  });
  const lists = (open: boolean) => (
    <MemoryRouter>
      <QueryClientProvider client={app.queryClient}>
        {open ? <ReferenceLists /> : null}
      </QueryClientProvider>
    </MemoryRouter>
  );
  const view = render(lists(false));
  const panel = (surface: string) => screen.getByTestId(`${surface}-references`);
  const rows = (surface: string) => panel(surface).querySelectorAll("[data-reference-rows]");
  const referenceReads = ["referenced-by", "referenced-by-count", "references"];
  try {
    await screen.findByText(wholeText("Signed in as alice"));
    view.rerender(lists(true));
    for (const surface of ["header", "details"]) {
      await waitFor(() => expect(rows(surface)).toHaveLength(20));
      const more = () =>
        within(panel(surface)).getByRole("button", {
          name: surface === "details" ? SHOW_MORE : "Show more",
        });
      await user.click(more());
      await waitFor(() => expect(rows(surface)).toHaveLength(40));
      expect(panel(surface)).toHaveTextContent("Comment 21 cites the issue.");
      await user.click(more());
      await within(panel(surface)).findByRole("button", { name: "Retry" });
    }
    await waitFor(() => expect(panel("document")).toHaveTextContent("Comment 1 cites the issue."));
    await waitFor(() =>
      expect(
        queryClient.isFetching({
          predicate: (query) => referenceReads.includes(String(query.queryKey[0])),
        })
      ).toBe(0)
    );

    await user.click(await signOutItem(user));
    await screen.findByRole("link", { name: "Sign in with Google" });
    view.rerender(lists(false));
    login = "bob";
    view.rerender(lists(true));
    expect(app.queryClient).toBe(queryClient);
    for (const surface of ["header", "details", "document"]) {
      expect(within(panel(surface)).getByText("Loading references…")).toBeInTheDocument();
      expect(panel(surface)).not.toHaveTextContent("cites the issue.");
      expect(within(panel(surface)).queryByRole("button")).toBeNull();
    }
    expect(panel("details")).not.toHaveTextContent("Referenced by (45)");

    await act(async () => {
      bobPage.resolve(referencedByPageAt(ISSUE, bobRows));
      bobCount.resolve({ count: 3 });
      bobWhole.resolve({ edges: bobRows.slice(0, 1), node: document });
    });
    for (const surface of ["header", "details"]) {
      await waitFor(() => expect(rows(surface)).toHaveLength(3));
      expect(panel(surface)).toHaveTextContent("Comment 101 cites the issue.");
      expect(panel(surface)).not.toHaveTextContent("Comment 21 cites the issue.");
    }
    await waitFor(() =>
      expect(panel("document")).toHaveTextContent("Comment 101 cites the issue.")
    );
    expect(panel("document")).not.toHaveTextContent("Comment 1 cites the issue.");
    expect([...pageReads].sort()).toEqual([
      "alice details 0",
      "alice details 20",
      "alice details 40",
      "alice header 0",
      "alice header 20",
      "alice header 40",
      "bob details 0",
      "bob header 0",
    ]);
  } finally {
    view.unmount();
    app.teardown();
    queryClient.clear();
    for (const read of reads) read.mockRestore();
  }
});

for (const transition of ["login replacement", "confirmed sign-out"] as const) {
  test(`a waiting quote cannot reach the next composer after ${transition}`, async () => {
    let login = "alice";
    const app = renderApp({ whoAmI: async () => ({ event_head: "0", kind: "user", login }) });
    const key = ["conversation-composer", "CORE-1"];
    const name = hashKey(key);
    const received: string[] = [];
    try {
      await screen.findByText(wholeText("Signed in as alice"));
      quoteInto(key, ["Alice's private selection"]);
      await act(() => app.queryClient.invalidateQueries({ queryKey: ["whoami"] }));
      act(() => writesOf(app.queryClient).dropLogin("bob"));
      expect(quoteWaiting(name)).toBe(true);

      if (transition === "login replacement") {
        login = "bob";
        await act(() => app.queryClient.invalidateQueries({ queryKey: ["whoami"] }));
        await screen.findByText(wholeText("Signed in as bob"));
      } else {
        act(() => writesOf(app.queryClient).dropLogin("alice"));
      }

      const next = renderHook(() => useQuoteIntake(name, (blocks) => received.push(...blocks)));
      try {
        act(() => quoteInto(key, ["New selection"]));
        expect(received).toEqual(["New selection"]);
      } finally {
        next.unmount();
      }
    } finally {
      app.teardown();
    }
  });
}

function keptDrafts(): string[] {
  return entryNames(window.sessionStorage, "dispatch.draft:").sort();
}

test("another person's sign-in keeps the earlier drafts private and returns them to their owner", async () => {
  let login = "alice";
  const app = renderApp({
    whoAmI: async () => ({ event_head: "0", kind: "user", login }),
  });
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
    expectNoLiveDraft(liveViewsOf(app.queryClient));
    const bobs = unsentDraftsOf(app.queryClient);
    expect({
      alice: keptForAlice.map(({ key }) => key),
      bob: {
        answer: answerDraft("ask-1"),
        away: bobs.readAway("composer", null),
        composer: bobs.read("composer"),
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
      bob: { answer: "", away: undefined, composer: undefined, kept: keptForAlice, reply: "" },
    });

    login = "alice";
    act(() => tab.postMessage("alice"));
    await screen.findByText(wholeText("Signed in as alice"));
    const returned = unsentDraftsOf(app.queryClient);
    expect(returned.read("composer")).toEqual(draft);
    expect(returned.readAway("composer", null)?.draft).toEqual(draft);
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
    spyOn(api, "listAgentComments").mockResolvedValue([]),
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

    await user.click(await signOutItem(user));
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
    spyOn(api, "listAgentComments").mockResolvedValue([]),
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

    await user.click(await signOutItem(user));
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

    await user.click(await signOutItem(user));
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

    await user.click(await signOutItem(user));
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

    await user.click(await signOutItem(user));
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

    await user.click(await signOutItem(user));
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
      await user.click(await signOutItem(user));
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

    await user.click(await signOutItem(user));
    await answersIn(tabs[2], 2);
    await waitFor(() => expect(app.asked).toHaveLength(1));
    expect(app.asked[0]).toBe(`Sign out and discard ${named}${elsewhere}?${listed}`);

    await user.click(await signOutItem(user));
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
    await user.click(await signOutItem(user));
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
    fireEvent.pointerDown(document.body);
    expect(asksBeforeLeaving()).toBe(true);
  } finally {
    window.removeEventListener("click", stay);
    app.teardown();
  }
});
